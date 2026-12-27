package blobstore

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config reaches an S3-compatible bucket: AWS, R2, Backblaze, MinIO, Garage.
type S3Config struct {
	// Endpoint is a URL; its scheme picks TLS. Empty: AWS for Region.
	Endpoint       string
	Region         string
	Bucket         string
	ForcePathStyle bool
	// Empty keys fall back to the AWS environment variables, then the instance's IAM role.
	AccessKeyID     string
	SecretAccessKey string
	// CAFile adds a PEM bundle to the system roots, for an endpoint behind an internal CA.
	CAFile string
}

// partSize bounds an upload of unknown length to one 16 MiB buffer instead of the client's default.
const partSize = 16 << 20

// S3 is a Store on one bucket. Metadata keys come back lower-cased: S3 does not keep their case.
type S3 struct {
	c      *minio.Client
	bucket string
}

// NewS3 builds the client; it reaches the bucket only on the first request.
func NewS3(cfg S3Config) (*S3, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("blobstore: S3 needs a bucket")
	}
	host, secure := "s3.amazonaws.com", true
	if cfg.Region != "" && cfg.Region != "us-east-1" {
		host = "s3." + cfg.Region + ".amazonaws.com"
	}
	if cfg.Endpoint != "" {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("blobstore: S3 endpoint %q is not an http(s) URL", cfg.Endpoint)
		}
		host, secure = u.Host, u.Scheme == "https"
	}
	creds := credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, "")
	if cfg.AccessKeyID == "" {
		creds = credentials.NewChainCredentials([]credentials.Provider{&credentials.EnvAWS{}, &credentials.IAM{}})
	}
	tr, err := minio.DefaultTransport(secure)
	if err != nil {
		return nil, err
	}
	if cfg.CAFile != "" && secure {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("blobstore: no certificate in %s", cfg.CAFile)
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	lookup := minio.BucketLookupAuto
	if cfg.ForcePathStyle {
		lookup = minio.BucketLookupPath
	}
	c, err := minio.New(host, &minio.Options{
		Creds: creds, Secure: secure, Region: cfg.Region, BucketLookup: lookup, Transport: tr,
	})
	if err != nil {
		return nil, err
	}
	return &S3{c: c, bucket: cfg.Bucket}, nil
}

// s3Missing reports an S3 missing-object error. HeadObject (Attrs and Open's initial Stat) carries
// no XML body, so minio-go maps any bodiless 404 to NoSuchKey.
func s3Missing(err error) bool {
	resp := minio.ToErrorResponse(err)
	return resp.Code == minio.NoSuchKey || resp.Code == "NotFound" ||
		(resp.Code == "" && resp.StatusCode == http.StatusNotFound)
}

// Open implements Store.
func (s *S3) Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	var opts minio.GetObjectOptions
	switch {
	case length > 0:
		if err := opts.SetRange(offset, offset+length-1); err != nil {
			return nil, err
		}
	case length == 0:
		if err := s.exists(ctx, key); err != nil {
			return nil, err
		}
		return io.NopCloser(strings.NewReader("")), nil
	case offset > 0:
		if err := opts.SetRange(offset, 0); err != nil {
			return nil, err
		}
	}
	obj, err := s.c.GetObject(ctx, s.bucket, key, opts)
	if err == nil {
		_, err = obj.Stat()
	}
	if err != nil {
		if obj != nil {
			_ = obj.Close()
		}
		if s3Missing(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return obj, nil
}

func (s *S3) exists(ctx context.Context, key string) error {
	_, err := s.Attrs(ctx, key)
	return err
}

// Put implements Store.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Attrs, error) {
	info, err := s.c.PutObject(ctx, s.bucket, key, r, -1, minio.PutObjectOptions{
		PartSize: partSize, ContentType: opts.ContentType, UserMetadata: opts.Metadata,
	})
	if err != nil {
		return Attrs{}, err
	}
	return Attrs{
		Key: key, Size: info.Size, ContentType: opts.ContentType, Metadata: opts.Metadata,
		Updated: cmp.Or(info.LastModified, time.Now().UTC()),
	}, nil
}

// Attrs implements Store.
func (s *S3) Attrs(ctx context.Context, key string) (Attrs, error) {
	info, err := s.c.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if s3Missing(err) {
			return Attrs{}, ErrNotFound
		}
		return Attrs{}, err
	}
	var meta map[string]string
	for k, v := range info.UserMetadata {
		if meta == nil {
			meta = map[string]string{}
		}
		meta[strings.ToLower(k)] = v
	}
	return Attrs{
		Key: key, Size: info.Size, ContentType: info.ContentType, Metadata: meta, Updated: info.LastModified,
	}, nil
}

// Delete implements Store.
func (s *S3) Delete(ctx context.Context, key string) error {
	err := s.c.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
	if err != nil && s3Missing(err) {
		return nil
	}
	return err
}

// List implements Store.
func (s *S3) List(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var keys []string
	for o := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{
		Prefix: prefix, StartAfter: startAfter, Recursive: true, MaxKeys: min(limit, 1000),
	}) {
		if o.Err != nil {
			return nil, o.Err
		}
		if strings.HasSuffix(o.Key, "/") {
			continue
		}
		keys = append(keys, o.Key)
		if len(keys) >= limit {
			break
		}
	}
	return keys, nil
}

// S3ConfigFromEnv reads the POSEIDON_S3_* connection every S3-backed store shares, for bucket.
func S3ConfigFromEnv(getenv func(string) string, bucket string) S3Config {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	return S3Config{
		Endpoint: get("POSEIDON_S3_ENDPOINT"), Region: get("POSEIDON_S3_REGION"), Bucket: bucket,
		ForcePathStyle: strings.EqualFold(get("POSEIDON_S3_FORCE_PATH_STYLE"), "true"),
		AccessKeyID:    get("POSEIDON_S3_ACCESS_KEY_ID"), SecretAccessKey: get("POSEIDON_S3_SECRET_ACCESS_KEY"),
		CAFile: get("POSEIDON_S3_CA_FILE"),
	}
}
