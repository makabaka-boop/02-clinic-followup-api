# Clinic Follow-up API - Evaluation Image

The Go service manages patients, follow-up plans, generated tasks, completion records, tags, overdue processing, and statistics. PostgreSQL is required at runtime and the service listens on port 8102.

## Build the evaluation image

```bash
./build_benzhi_docker.sh clinic-followup-eval linux/amd64
./build_benzhi_docker.sh clinic-followup-eval-arm64 linux/arm64
```

## Verify inside the container

```bash
go version
go build ./...
go test ./...
DATABASE_URL='postgres://user:password@host:5432/clinic?sslmode=disable' go run .
```

The image starts in `bash` and contains the full Go toolchain and downloaded modules.
