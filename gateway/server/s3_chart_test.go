package server

import (
	"bytes"
	"maps"
	"os/exec"
	"strings"
	"testing"
)

// storage.* configures the shared backend and default bucket; modules.{dump,transcripts},
// gateway.packs and storage.attachments override bucket, prefix or backend individually.
func TestTheChartPointsTheBucketsAtS3(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	s3 := map[string]any{
		"endpoint": "http://garage.garage.svc:3900", "region": "garage", "forcePathStyle": true,
		"credentialsSecret": map[string]any{"name": "poseidon-s3"},
		"caSecret":          map[string]any{"name": "garage-ca"},
	}
	for _, tc := range []struct {
		name    string
		values  map[string]any
		env     map[string]string // literal values; "secret:<name>/<key>" for a secretKeyRef
		volumes []string          // secrets mounted on the pod
		fails   string
	}{
		{"a bucket without a backend", map[string]any{
			"storage": map[string]any{"bucket": "poseidon"},
		}, nil, nil, "set storage.backend or gateway.packs.backend"},
		{"gcs with separate buckets at root", map[string]any{
			"storage": map[string]any{"backend": "gcs", "s3": s3, "attachments": map[string]any{"bucket": "poseidon-attachments", "prefix": ""}},
			"modules": map[string]any{
				"dump":        map[string]any{"enabled": true, "bucket": "example-dump", "prefix": ""},
				"transcripts": map[string]any{"enabled": true, "bucket": "poseidon-transcripts", "prefix": ""},
			},
			"gateway": map[string]any{"packs": map[string]any{"bucket": "poseidon-packs", "prefix": ""}},
		}, map[string]string{
			"POSEIDON_BLOB_BACKEND":       "gcs",
			"POSEIDON_DUMP_BUCKET":        "example-dump",
			"POSEIDON_DUMP_PREFIX":        "/",
			"POSEIDON_TRANSCRIPTS_BUCKET": "poseidon-transcripts",
			"POSEIDON_TRANSCRIPTS_PREFIX": "/",
			"POSEIDON_PACKS_BUCKET":       "poseidon-packs",
			"POSEIDON_PACKS_PREFIX":       "/",
			"POSEIDON_ATTACHMENTS_BUCKET": "poseidon-attachments",
			"POSEIDON_ATTACHMENTS_PREFIX": "/",
		}, nil, ""},
		{"s3 with one shared bucket", map[string]any{
			"storage": map[string]any{"backend": "s3", "bucket": "poseidon", "s3": s3},
		}, map[string]string{
			"POSEIDON_BLOB_BACKEND":         "s3",
			"POSEIDON_BLOB_BUCKET":          "poseidon",
			"POSEIDON_S3_ENDPOINT":          "http://garage.garage.svc:3900",
			"POSEIDON_S3_REGION":            "garage",
			"POSEIDON_S3_FORCE_PATH_STYLE":  "true",
			"POSEIDON_S3_ACCESS_KEY_ID":     "secret:poseidon-s3/AWS_ACCESS_KEY_ID",
			"POSEIDON_S3_SECRET_ACCESS_KEY": "secret:poseidon-s3/AWS_SECRET_ACCESS_KEY",
			"POSEIDON_S3_CA_FILE":           "/etc/poseidon/s3-ca/ca.crt",
		}, []string{"garage-ca"}, ""},
		{"s3 on AWS with the node's role", map[string]any{
			"storage": map[string]any{"backend": "s3", "bucket": "poseidon", "s3": map[string]any{"region": "eu-central-1"}},
		}, map[string]string{
			"POSEIDON_BLOB_BACKEND": "s3",
			"POSEIDON_BLOB_BUCKET":  "poseidon",
			"POSEIDON_S3_REGION":    "eu-central-1",
		}, nil, ""},
		{"s3 without a bucket", map[string]any{
			"modules": map[string]any{"transcripts": map[string]any{"enabled": true, "backend": "s3"}},
		}, nil, nil, "modules.transcripts.backend s3 needs modules.transcripts.bucket or storage.bucket"},
		{"the store of a module that is off", map[string]any{
			"modules": map[string]any{"transcripts": map[string]any{"enabled": false, "backend": "s3"}},
		}, map[string]string{}, nil, ""},
		{"an unknown backend", map[string]any{
			"modules": map[string]any{"dump": map[string]any{"backend": "nfs"}},
		}, nil, nil, "gcs"},
		{"fs for every store but one that names gcs", map[string]any{
			"storage": map[string]any{"backend": "fs", "bucket": "poseidon", "fs": map[string]any{"existingClaim": "blobs"}},
			"modules": map[string]any{
				"dump":        map[string]any{"enabled": true, "prefix": "custom/dump/"},
				"transcripts": map[string]any{"enabled": true, "backend": "gcs", "bucket": "gcs-transcripts", "prefix": ""},
			},
			"gateway": map[string]any{"replicas": 1},
		}, map[string]string{
			"POSEIDON_BLOB_BACKEND":        "fs",
			"POSEIDON_BLOB_BUCKET":         "poseidon",
			"POSEIDON_BLOB_FS_ROOT":        "/var/lib/poseidon/blobs",
			"POSEIDON_DUMP_PREFIX":         "custom/dump/",
			"POSEIDON_TRANSCRIPTS_BUCKET":  "gcs-transcripts",
			"POSEIDON_TRANSCRIPTS_PREFIX":  "/",
			"POSEIDON_TRANSCRIPTS_BACKEND": "gcs",
		}, nil, ""},
		{"s3 for the pack cache alone", map[string]any{
			"storage": map[string]any{"backend": "s3", "s3": map[string]any{"region": "eu-central-1"}},
			"gateway": map[string]any{"packs": map[string]any{"bucket": "packs"}},
		}, map[string]string{
			"POSEIDON_BLOB_BACKEND": "s3",
			"POSEIDON_PACKS_BUCKET": "packs",
			"POSEIDON_S3_REGION":    "eu-central-1",
		}, nil, ""},
		{"s3 for the attachments alone", map[string]any{
			"storage": map[string]any{"s3": map[string]any{"region": "eu-central-1"},
				"attachments": map[string]any{"backend": "s3", "bucket": "attachments"}},
		}, map[string]string{
			"POSEIDON_ATTACHMENTS_BUCKET":  "attachments",
			"POSEIDON_ATTACHMENTS_BACKEND": "s3",
			"POSEIDON_S3_REGION":           "eu-central-1",
		}, nil, ""},
		{"fs without a volume", map[string]any{
			"storage": map[string]any{"backend": "fs", "bucket": "poseidon"},
			"gateway": map[string]any{"replicas": 1},
		}, nil, nil, "needs storage.fs.existingClaim"},
		{"fs with more than one replica", map[string]any{
			"storage": map[string]any{"backend": "fs", "bucket": "poseidon", "fs": map[string]any{"existingClaim": "blobs"}},
			"gateway": map[string]any{"replicas": 2},
		}, nil, nil, "gateway.replicas must be 1"},
		{"fs for a module that is off", map[string]any{
			"modules": map[string]any{"dump": map[string]any{"enabled": false, "backend": "fs"}},
		}, map[string]string{}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := valuesFile(t, tc.values)
			if tc.fails != "" {
				var stderr bytes.Buffer
				args := append([]string{"template", "poseidon", chart, "-f", file}, requiredChartValues...)
				cmd := exec.Command(helm, args...)
				cmd.Stderr = &stderr
				if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), tc.fails) {
					t.Fatalf("render = %v %s, want it to fail with %q", err, stderr.String(), tc.fails)
				}
				return
			}
			pod := renderGatewayPod(t, helm, chart, file)
			got := map[string]string{}
			for _, e := range pod.Containers[0].Env {
				if !strings.Contains(e.Name, "_S3_") && !strings.HasPrefix(e.Name, "POSEIDON_DUMP_") &&
					!strings.HasPrefix(e.Name, "POSEIDON_TRANSCRIPTS_") && !strings.HasPrefix(e.Name, "POSEIDON_BLOB_") &&
					!strings.HasPrefix(e.Name, "POSEIDON_ATTACHMENTS_") &&
					e.Name != "POSEIDON_PACKS_BUCKET" && e.Name != "POSEIDON_PACKS_PREFIX" && e.Name != "POSEIDON_PACKS_BACKEND" {
					continue
				}
				if e.Value != nil {
					got[e.Name] = *e.Value
				} else {
					got[e.Name] = "secret:" + e.ValueFrom.SecretKeyRef.Name + "/" + e.ValueFrom.SecretKeyRef.Key
				}
			}
			if !maps.Equal(got, tc.env) {
				t.Errorf("env = %v, want %v", got, tc.env)
			}
			var secrets []string
			for _, v := range pod.Volumes {
				if strings.Contains(v.Secret.SecretName, "ca") {
					secrets = append(secrets, v.Secret.SecretName)
				}
			}
			if strings.Join(secrets, ",") != strings.Join(tc.volumes, ",") {
				t.Errorf("CA volumes = %v, want %v", secrets, tc.volumes)
			}
		})
	}
}
