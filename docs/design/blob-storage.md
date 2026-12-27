# Blob storage

**Every gateway feature that keeps bytes outside Postgres keeps them in one `pkg/blobstore` store:
a Google Cloud Storage bucket, an S3-compatible bucket, or a directory on local disk.** Shared
backend and default-bucket settings live under top-level `storage.*`; each store isolates its keys
under its own prefix (`dump/`, `transcripts/`, `packs/`, `attachments/`) and may override its bucket, prefix or
backend individually.

| Store | Helm config | Env overrides | Default prefix | Keeps |
| --- | --- | --- | --- | --- |
| File dump (`dump` module) | `modules.dump.{bucket,prefix,backend}` | `POSEIDON_DUMP_{BUCKET,PREFIX,BACKEND}` | `dump/` | uploads and pages |
| Transcripts (`transcripts` module) | `modules.transcripts.{bucket,prefix,backend}` | `POSEIDON_TRANSCRIPTS_{BUCKET,PREFIX,BACKEND}` | `transcripts/` | each vessel's latest transcript snapshot |
| Pack tarball cache | `gateway.packs.{bucket,prefix,backend}` | `POSEIDON_PACKS_{BUCKET,PREFIX,BACKEND}` | `packs/` | built revision tarballs; a miss rebuilds from Postgres |
| Chat attachments (core) | `storage.attachments.{bucket,prefix,backend}` | `POSEIDON_ATTACHMENTS_{BUCKET,PREFIX,BACKEND}` | `attachments/` | every pasted or dropped file, keyed by its `message_attachments` id |

A store resolves its bucket from its own override, else `storage.bucket` (`POSEIDON_BLOB_BUCKET`);
with no bucket it is off. Its backend is its own override, else `storage.backend`
(`POSEIDON_BLOB_BACKEND`); there is no default backend: the chart refuses, and the gateway fails to open, a store
with a bucket but no backend. Setting `prefix: ""` in Helm (or `POSEIDON_*_PREFIX=/`
outside Helm) writes objects at the bucket root instead of under a prefix.

## Chat attachments

A chat attachment's bytes live in the attachments store under its row's id; `message_attachments`
keeps only who sent it, where and its size. With no bucket the gateway refuses uploads (`503
attachments_unconfigured`) and the composer shows its reason on the failed file. The smallest deployment
that keeps them is `storage.backend: fs` plus a bucket name on one PVC (Local directory, below).

- **Upload:** the bytes go to the store first, then the row; a failed insert deletes them again.
- **Serve:** the dashboard and `/agent/image` authorize on the row, then stream the object with its
  `Content-Length`; a row whose bytes are in neither Postgres nor the store answers 404.
- **Cleanup:** the hourly sweep deletes unsent uploads' rows, then every object older than an hour
  that no row names (swept uploads, rows a deleted message cascaded away). It deletes only keys
  shaped like an attachment id, but give the store its own prefix or bucket all the same, and
  restore the database before a gateway starts against an existing bucket.
- **Moving rows written before blobs:** the gateway leader copies each row's bytes into the store
  and clears them from Postgres, logging the rows left (`chat: attachment bytes left in Postgres`,
  `remaining`; each new leader logs it once, `0` included). It waits ten minutes after taking the lead, so a rolling update has
  finished before rows lose their bytes, retries a failed pass ten minutes later, and checks again
  hourly. The release that drops the column refuses to boot while
  any row still holds bytes.

## Why one interface

`blobstore.Store` is `Put`, `Open` (a byte range), `Attrs`, `Delete` and `List`: the plain
operations every backend has, with no versioning or conditional writes. `blobstore.Prefix` scopes
any store under a key prefix. The dump needs GCS-style generations (a share link stops resolving
once its path is uploaded again), so on s3 and fs it runs on `pkg/genstore`, which keeps them over
any `Store`. On GCS the dump keeps its own client, which uses the bucket's native generations and
honours the same configured prefix.

## Configure

### Single bucket on S3, R2, MinIO, Garage

```yaml
storage:
  backend: s3
  bucket: poseidon
  s3:
    endpoint: http://minio.minio.svc:9000   # empty: AWS for the region
    region: us-east-1
    forcePathStyle: true                    # MinIO and Garage
    credentialsSecret: {name: poseidon-s3}  # empty: AWS env, then the node's IAM role
    caSecret: {name: minio-ca}              # an endpoint behind an internal CA
```

Every enabled store (`dump`, `transcripts`, `packs`, attachments) shares `poseidon` under `dump/`,
`transcripts/`, `packs/`, and `attachments/`. The env vars are `POSEIDON_BLOB_BACKEND`, `POSEIDON_BLOB_BUCKET`,
`POSEIDON_S3_ENDPOINT`, `_REGION`, `_FORCE_PATH_STYLE`, `_ACCESS_KEY_ID`, `_SECRET_ACCESS_KEY` and
`_CA_FILE`. The bucket needs neither versioning nor conditional writes, so any number of gateway
replicas share it.

### GCS

The gateway authenticates with Application Default Credentials: on GKE, the `poseidon-gateway`
service account's Workload Identity, granted `roles/storage.objectUser` on the bucket(s).

One shared bucket:

```yaml
storage:
  backend: gcs
  bucket: acme-poseidon
```

Or one dedicated bucket per store at bucket root (`prefix: ""`):

```yaml
storage:
  backend: gcs
modules:
  dump:        {bucket: acme-poseidon-dump, prefix: ""}
  transcripts: {bucket: acme-poseidon-transcripts, prefix: ""}
gateway:
  packs:       {bucket: acme-poseidon-packs, prefix: ""}
```

### Local directory (fs)

For a single-node install: k3s, a laptop, a homelab.

```yaml
storage:
  backend: fs
  bucket: poseidon
  fs:
    existingClaim: poseidon-blobs   # ReadWriteOnce is enough
    root: /var/lib/poseidon/blobs   # the default
gateway:
  replicas: 1
```

Outside Helm: `POSEIDON_BLOB_BACKEND=fs`, `POSEIDON_BLOB_BUCKET=poseidon`, and
`POSEIDON_BLOB_FS_ROOT=/some/dir`. Each bucket is a subdirectory of the root.

The chart refuses fs without a claim, since objects on the container's own disk vanish with the
pod, and with more than one replica. With fs it replaces the gateway pod on upgrade instead of
surging a second one that would share, or wait forever to attach, the volume, so every upgrade or
restart is a short outage.

On disk each object is one file: its bytes, then a JSON trailer of its attributes. A write goes to
a temporary file beside it and is renamed into place, so a failed upload leaves the old object.
Key segments are escaped, so no key reaches outside its bucket's directory and an object `a` never
collides with objects under `a/`.

Limits:

- A key segment longer than about 250 bytes fails: file names stop at 255.
- On a case-insensitive file system (macOS's default), `A` and `a` are one object.
- Listing reads the whole directory a prefix names on every page: fine for one team, slow for a
  dump with hundreds of thousands of objects.

## Mixing backends

A store's own override wins, so the transcripts can stay on GCS while the rest move:

```yaml
storage:
  backend: s3
  bucket: poseidon
  s3: {region: eu-central-1}
modules:
  transcripts: {backend: gcs, bucket: acme-poseidon-transcripts, prefix: ""}
```

Changing a store's backend or prefix does not move its objects: the new location starts empty. No
plain copy carries them across backends either: fs files carry escaped names and an attributes
trailer, and the dump holds plain keys on GCS where s3 and fs hold genstore's `m/`, `d/`, `t/` layout.
