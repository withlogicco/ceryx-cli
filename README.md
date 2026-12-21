# Ceryx CLI

Command line tool that runs and manages [Ceryx](https://github.com/withlogicco/ceryx): its server, config, database, routes and certificates.

## Install

### Install script

Installs the latest release to `/usr/local/bin` (uses `sudo` if needed):

```sh
curl -fsSL https://raw.githubusercontent.com/withlogicco/ceryx-cli/main/install.sh | sh
```

Set `CERYX_VERSION=v0.1.0` for a specific release or `INSTALL_DIR=~/.local/bin` for another directory, e.g. `curl -fsSL … | INSTALL_DIR=~/.local/bin sh`.

### Download from the latest release

Binaries for macOS and Linux (arm64, amd64) are on the [releases](https://github.com/withlogicco/ceryx-cli/releases) page as `ceryx_<os>_<arch>`:

```sh
os=$(uname -s | tr A-Z a-z); arch=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
curl -fsSL -o ceryx "https://github.com/withlogicco/ceryx-cli/releases/latest/download/ceryx_${os}_${arch}"
chmod +x ceryx && sudo mv ceryx /usr/local/bin/
```

### Install with Go

```sh
go install github.com/withlogicco/ceryx-cli/cmd/ceryx@latest
```

### Install with bin

With [bin](https://github.com/marcosnils/bin):

```sh
bin install github.com/withlogicco/ceryx-cli
```

## Configure

The CLI is configured with environment variables. Flags override them.

| Variable | Flag | Default | Purpose |
|---|---|---|---|
| `CERYX_STORAGE_BACKEND` |  | `sqlite` | Storage backend: `sqlite` or `redis`. |
| `CERYX_SQLITE_PATH` | `--db` | `/var/lib/ceryx/db.sqlite` | SQLite database file. |
| `CERYX_TEMPLATES_DIR` | `--templates-dir` | `/etc/ceryx/templates` | Config templates. |
| `CERYX_CONFIG_ROOT` | `--config-root` | `/etc` | Where rendered config is written. |
| `CERYX_AUTO_SSL_DIR` |  | `/var/lib/ceryx/auto-ssl` | Automatic certificate storage. |
| `CERYX_PID_FILE` | `--pid-file` | `/run/nginx.pid` | nginx PID file. |
| `CERYX_NGINX_BIN` | `--nginx` | `nginx` | nginx binary, looked up on `PATH`. |
| `CERYX_API_URL` | `--api-url` | `http://localhost:8080` | Ceryx API URL. |
| `CERYX_OUTPUT` | `-o`, `--output` | `text` | Output format: `text` or `json`. |

`ceryx config get` shows every Ceryx setting with its effective value.

## Output

Output is human-readable text by default: lists are tables and single objects are `key  value` lines, with nested keys joined by dots and `null` shown as `-`. Pass `-o json` (or set `CERYX_OUTPUT=json`) for JSON with sorted keys.

Data goes to stdout; errors and progress messages go to stderr. Errors are `error: <message>` in text mode and `{"error":"<message>","code":<exit code>}` in JSON mode.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Unexpected error |
| `2` | Usage error (bad flags or arguments, missing `--yes` without a terminal, unknown setting) |
| `3` | Not found or not running (API 404, missing database or backup file, server not running) |
| `4` | Wrong state (API 409, server already running, database newer than the CLI, Redis backend for `db`) |
| `5` | Can't connect to the API or open the database |
| `6` | Input rejected (API 400 or 422, `nginx -t` failure, failed integrity check) |

## Server

`ceryx server` starts and stops nginx the way the ceryx image's entrypoint does. Run it as root inside the container.

### Start

```console
$ ceryx server start --detach
rendered 4 config files
applied 0001_initial
started (pid 57)
```

`start` runs these steps in order:

1. Exit `4` if the server is already running.
2. Render the config, as `ceryx config render` (skip with `--no-config-render`).
3. Migrate the database, as `ceryx db migrate` (skip with `--no-db-migrate`; skipped on the Redis backend).
4. Create the database and `CERYX_AUTO_SSL_DIR` directories, owned by `www-data`.
5. Set `CERYX_LOG_LEVEL` from `CERYX_DEBUG`.
6. Start nginx with `-c <config-root>/nginx/nginx.conf`.

Without `--detach`, the CLI process is replaced by nginx (`daemon off;`), so in a container nginx is PID 1 and gets signals directly. That makes it usable as the image's command:

```sh
docker run --entrypoint ceryx ghcr.io/withlogicco/ceryx:<tag> server start
```

The ceryx `nginx.conf` sets the PID file path (`pid /run/nginx.pid;`). `start` exits `2` if `--pid-file` / `CERYX_PID_FILE` doesn't match it.

### Status, stop, kill, reload and restart

```console
$ ceryx server status
running (pid 57)
$ ceryx server reload
reloaded (pid 57)
$ ceryx server stop
stopped (pid 57)
$ ceryx server status
not running
$ echo $?
3
```

- **`status`** exits `0` when the server is running and `3` when it isn't. `-o json` prints `{"running":true,"pid":57,"pid_file":"/run/nginx.pid"}`.
- **`stop`** sends `SIGQUIT` (graceful shutdown) and waits up to `--timeout` (default 30s). It doesn't escalate on its own.
- **`kill`** sends `SIGTERM` (fast shutdown), or another signal with `--signal KILL`, and waits up to `--timeout` (default 10s).
- **`reload`** checks the config with `nginx -t` and sends `SIGHUP`. A failed check exits `6` and sends nothing. `--config-render` renders the config first, and rolls it back if the check fails.
- **`restart`** runs `stop`, then `start --detach` with the same flags. Restarting the server that is PID 1 in a container ends the container.

## Config

### Show settings

`ceryx config get` prints every `CERYX_*` setting the ceryx image reads, with its effective value: from the environment, otherwise the image's default. The output can be sourced by a shell:

```console
$ ceryx config get sqlite_path storage_backend log_level
CERYX_SQLITE_PATH=/var/lib/ceryx/db.sqlite
CERYX_STORAGE_BACKEND=sqlite
CERYX_LOG_LEVEL=info
```

- Names are case-insensitive and the `CERYX_` prefix is optional. An unknown name exits `2` and suggests the closest match.
- `-v` adds where each value came from: `env`, `default`, or `derived`. `CERYX_LOG_LEVEL` is always derived from `CERYX_DEBUG`, as the image's entrypoint does.
- Secrets (`CERYX_REDIS_PASSWORD`) print as `********` unless you pass `--show-secrets`.
- Any `CERYX_*` variable that isn't a known setting prints `warning: unknown setting CERYX_...` on stderr, to catch typos. The deprecated `CERYX_SSL_DEFAULT_CERTIFICATE` and `CERYX_SSL_DEFAULT_KEY` are shown only when set.

```console
$ ceryx config get sqlite_path -o json
{
  "CERYX_SQLITE_PATH": {
    "value": "/var/lib/ceryx/db.sqlite",
    "source": "default"
  }
}
```

### Render the nginx config

`ceryx config render` replaces the image entrypoint's dockerize step. It renders every file under `CERYX_TEMPLATES_DIR` (default `/etc/ceryx/templates`) to the same relative path under `CERYX_CONFIG_ROOT` (default `/etc`), then checks the result with `nginx -t`. If the check fails, every file is put back as it was and the command exits `6`.

```console
$ ceryx config render --dry-run     # print a diff, write nothing
$ ceryx config render
rendered /etc/nginx/conf.d/api.conf
rendered /etc/nginx/nginx.conf
```

- Templates use Go's `text/template` with `.Env` and the dockerize functions `default` and `lower`.
- `--no-test` skips the `nginx -t` check, which is also skipped with a warning when nginx isn't found.
- `CERYX_DOCKERIZE_EXTRA_ARGS` is not supported and is ignored, with a warning.

## Database

The `db` commands work on the SQLite database at `CERYX_SQLITE_PATH` (default `/var/lib/ceryx/db.sqlite`, or `--db`). They support the `sqlite` storage backend only: with `CERYX_STORAGE_BACKEND=redis` they exit `4`.

Run them as root in the container, like the server. Files the CLI creates get the owner of their directory, so nginx workers (`www-data`) can still write to them.

### Migrate

```console
$ ceryx db migrate
applied 0001_initial
$ ceryx db migrate
no migrations to apply
$ ceryx db migrate --list
[X] 0001_initial
```

- `migrate` creates the database if it is missing and applies pending migrations. The schema version is kept in `PRAGMA user_version`.
- A database created by an earlier ceryx is marked as `0001_initial` without running it.
- A database newer than the CLI exits `4`.
- `--to N` migrates up or down to version `N`. Going down asks for confirmation in a terminal and needs `--yes` otherwise.
- `--to 0` removes the schema, but nginx still creates the table when it starts, so a restart brings it back until ceryx stops doing that.

### Back up

```console
$ ceryx db backup
/var/lib/ceryx/backups/db-20261212T170418Z.sqlite
$ ceryx db backup /backups/ceryx.sqlite
$ ceryx db backup - | gzip > ceryx.sqlite.gz
```

- Backups use `VACUUM INTO`, which is safe while the server is running.
- Without a path, the backup goes to `<db dir>/backups/` with a UTC timestamp, and `-` writes it to stdout.
- An existing file is not overwritten (exit `4`) unless you pass `--force`.

### Restore

```console
$ ceryx db restore /backups/ceryx.sqlite
backed up current database to /var/lib/ceryx/backups/db-20261212T170502Z.sqlite
restored /var/lib/ceryx/db.sqlite from /backups/ceryx.sqlite
```

- `restore` checks the backup with `PRAGMA integrity_check` and exits `6` if it fails.
- The current database is always backed up first, and pending migrations are applied after the restore.
- It refuses to run while the server is running (exit `4`) unless you pass `--force`. nginx keeps reading the replaced database until it reloads, so then run `ceryx server reload`.

### Flush

```console
$ ceryx db flush --yes
deleted 12 records
```

- `flush` deletes every route and certificate and keeps the schema. It asks for confirmation in a terminal and needs `--yes` otherwise.
- There is no automatic backup, so run `ceryx db backup` first.
- A running server keeps cached route settings for about 5 seconds; `ceryx server reload` clears them at once.

## Routes

### Create a route

Proxy `app.example.com` to the `app` service on port `8000`:

```console
$ ceryx routes set app.example.com app:8000
settings.certificate_path                 -
settings.enforce_https                    false
settings.key_path                         -
settings.mode                             proxy
settings.mtls_require_client_certificate  false
settings.mtls_trusted_ca                  -
settings.mtls_verify_depth                -
source                                    app.example.com
target                                    app:8000
```

`set` creates the route or replaces it whole: settings you leave out get server defaults.

### Patch a route

Turn on HTTPS enforcement and keep everything else, printing the result as JSON:

```console
$ ceryx routes patch app.example.com --enforce-https -o json
{
  "settings": {
    "certificate_path": null,
    "enforce_https": true,
    "key_path": null,
    "mode": "proxy",
    "mtls_require_client_certificate": false,
    "mtls_trusted_ca": null,
    "mtls_verify_depth": null
  },
  "source": "app.example.com",
  "target": "app:8000"
}
```

`patch` changes only the flags you pass and fails if the route does not exist:

```console
$ ceryx routes patch typo.example.com --enforce-https
error: No route found for typo.example.com (HTTP 404)
$ echo $?
3
```

Pass `--certificate-path ""` or `--key-path ""` to clear a value.

### Create a redirect

```console
$ ceryx routes set old.example.com https://app.example.com --mode redirect
settings.certificate_path                 -
settings.enforce_https                    false
settings.key_path                         -
settings.mode                             redirect
settings.mtls_require_client_certificate  false
settings.mtls_trusted_ca                  -
settings.mtls_verify_depth                -
source                                    old.example.com
target                                    https://app.example.com
```

### List routes

```console
$ ceryx routes list
SOURCE           TARGET                   MODE      ENFORCE_HTTPS
app.example.com  app:8000                 proxy     true
old.example.com  https://app.example.com  redirect  false
```

### Delete a route

Deleting succeeds even if the route is already gone:

```console
$ ceryx routes delete old.example.com
deleted old.example.com
$ ceryx routes get old.example.com
error: No route found for old.example.com (HTTP 404)
$ echo $?
3
```

## Certificates

### Upload a certificate

```console
$ ceryx certs set '*.example.com' --cert cert.pem --key key.pem --meta '{"vendor":"internal"}'
domain           *.example.com
has_certificate  true
has_chain        false
meta.issued_at   2026-11-10T22:13:33Z
meta.stored_at   1794348813
meta.vendor      internal
```

Add `--chain chain.pem` for intermediates. Any file flag accepts `-` to read stdin.

### See which certificate a domain gets

```console
$ ceryx certs get app.example.com -o json
{
  "domain": "app.example.com",
  "has_certificate": true,
  "has_chain": false,
  "meta": {
    "issued_at": "2026-11-10T22:13:33Z",
    "stored_at": 1794348813,
    "vendor": "internal"
  }
}
```

### List certificates

`EXPIRES_AT` and `VENDOR` come from the certificate's `meta.expires_at` and `meta.vendor`, and are empty when not set:

```console
$ ceryx certs list
DOMAIN         HAS_CHAIN  EXPIRES_AT  VENDOR
*.example.com  false                  internal
```

### Patch and delete

```console
$ ceryx certs patch '*.example.com' --meta '{"vendor":"acme"}'
$ ceryx certs delete '*.example.com'
```

`certs patch` changes a stored certificate without uploading it again. `--cert` and `--key` go together, and a new certificate drops the old chain unless you pass `--chain`.

Run `ceryx <command> --help` for all flags.

## Development

Builds and tests run in Docker, so only Docker with buildx is needed:

```sh
docker buildx build --target test .                           # go vet + go test
docker buildx build --platform darwin/arm64 --output bin .    # bin/ceryx for an Apple Silicon Mac
docker buildx build --platform darwin/arm64,linux/amd64 --output dist .  # dist/<os>_<arch>/ceryx
```

To try the CLI inside a real ceryx image, run `scripts/try-in-image.sh <tag>`. It builds a linux binary for the Docker host, mounts it as `/usr/local/bin/ceryx` in `ghcr.io/withlogicco/ceryx:<tag>` and opens a shell there. Add `--check` to run a scripted pass instead: `config render --dry-run`, `server start --detach`, `routes set`, `db backup`, `server reload` and `server stop`.

In VS Code these are the `build`, `build: release binaries` and `test` tasks; `bin/` is on the `PATH` of VS Code terminals.
