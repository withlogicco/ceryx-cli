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
| `CERYX_API_URL` | `--api-url` | `http://localhost:8080` | Ceryx API URL. |
| `CERYX_OUTPUT` | `-o`, `--output` | `text` | Output format: `text` or `json`. |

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

In VS Code these are the `build`, `build: release binaries` and `test` tasks; `bin/` is on the `PATH` of VS Code terminals.
