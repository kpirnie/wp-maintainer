<p align="center">
  <img src="assets/logo.png" alt="PodNest WP Maintainer" width="480">
</p>

WP Maintainer coordinates WordPress core, plugin, and theme updates, malware scans, and visual regression checks. Site managers can inspect staging, prepare and approve a review branch, verify production releases, and approve single-site database refreshes.

## Local preview

On Linux, install the Go version specified in [go.mod](go.mod) and a C compiler for SQLite. Start the web app with a private state directory.

```sh
go run ./cmd/wp-maintainer -data-dir ./data init-db
go run ./cmd/wp-maintainer -data-dir ./data serve
```

Open <http://localhost:8443> and set the initial administrator password. For a container preview, use `docker compose -f docker-compose.example.yaml up --build -d`.

WordPress and Git operations require a configured execution broker and site registration. The [setup and operator guide](docs/implementation-decisions.md) covers HTTPS, broker configuration, maintenance approvals, and SSH database refresh.

## Development

```sh
go build ./...
go vet ./...
```

The web app and execution broker entry points are in [cmd](cmd). The CI workflow checks Go builds and vet on `main` and `develop`. Branch pushes build the application image for GHCR with the `latest` tag for `main` and the `dev` tag for `develop`.

[MIT License](LICENSE)
