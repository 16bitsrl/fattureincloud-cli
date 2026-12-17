# CLI for Fatture in Cloud

A CLI for the [Fatture in Cloud](https://www.fattureincloud.it) API, with full API coverage, agent-oriented docs, and a practical XML import workflow for fattura elettronica files.

Website: [16bitsrl.github.io/fattureincloud-cli](https://16bitsrl.github.io/fattureincloud-cli/). See `CHANGELOG.md` for release notes.

CLI is developed by [16bit](https://16bit.it) and is not a Fatture in Cloud product.

## Install

`fic` is a single native binary (about 12 MB, starts in a few milliseconds) for macOS, Linux and Windows, on Intel and ARM. Nothing else is needed: no PHP, no runtime.

### macOS and Linux

```bash
curl -fsSL https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.sh | sh
```

This downloads the binary for your platform from the latest GitHub release, verifies its SHA-256 checksum, and installs it to `~/.local/bin/fic`.

Set `FIC_VERSION=2.0.0` to install a specific version, or `FIC_INSTALL_DIR=/usr/local/bin` to pick another directory.

### Windows (PowerShell)

```powershell
irm https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.ps1 | iex
```

### Manual download

Download `fic_<os>_<arch>.tar.gz` (`.zip` on Windows; `os` is `darwin`, `linux` or `windows`, `arch` is `amd64` or `arm64`) from the [latest release](https://github.com/16bitsrl/fattureincloud-cli/releases/latest), check it against `checksums.txt`, extract it and put `fic` on your `PATH`. The archive also contains shell completions in `completions/`.

```bash
tar -xzf fic_linux_amd64.tar.gz
mv fic ~/.local/bin/fic
```

### Upgrade

```bash
fic upgrade              # latest version
fic upgrade --check      # only tell whether a newer version is available
fic upgrade 2.0.0        # a specific version, older ones included
```

The download is verified against the release checksums before replacing the binary; if anything fails, the installed fic stays as it was. If you installed fic with a package manager, `fic upgrade` prints that manager's command instead.

Once a day fic checks whether a newer version exists and, if so, says so on stderr after the command output (JSON on stdout is untouched). Run `fic config set updates off` or set `FIC_NO_UPDATE_CHECK=1` to turn this off; it is also off when `CI` is set.

## Quick start

```bash
# Sign in with your Fatture in Cloud account
fic auth login

# Choose your default company (used by every command)
fic company set

# Overview: sign-in status, main commands, where to learn more
fic

# Every API operation, with method and path
fic api list

# Search helpers
fic clients search acme
fic suppliers search studio
fic products search consulting
```

`fic auth login` shows a link and a short code: open the link, sign in to Fatture in Cloud, enter the code and approve. It works over SSH too, and the sign-in is renewed automatically.

The sign-in is stored in the system keychain (macOS Keychain, Windows Credential Manager, Secret Service on Linux). With `FIC_NO_KEYRING=1` it is stored in `auth.json` in the config folder, readable only by you. Where the keychain cannot be used, `fic auth login` offers that file in a terminal; without a terminal (SSH, containers, CI) it stops before showing the sign-in link and tells you to run it with `FIC_NO_KEYRING=1`. With `FIC_NO_KEYRING=1` fic never reads the keychain: a sign-in stored there counts as signed out until you sign in again, and `fic auth logout` leaves it there (exit 3). Each config folder (`FIC_CONFIG_DIR`) has its own sign-in. `fic auth logout` removes it.

`--company-id` is optional on every command: fic uses the company chosen with `fic company set`, or `FIC_COMPANY_ID` when set. Pass `--company-id ID` to work on another company for one command.

### Permissions

The first sign-in grants **read-only** access. Write access is asked for only when it is needed:

```bash
fic api create-client --input '{"data":{"name":"Acme"}}'
# error: Missing permission: this command needs entity.clients:a.
# hint: Grant it with: fic auth grant entity.clients:a, ...

fic auth grant entity.clients:a     # approve in the browser, then run the command again
fic auth grant --full               # or full access to everything, without signing in again
fic auth status                     # who is signed in, permissions, default company
```

If you already know what you need, ask for it at sign-in with `fic auth login --grant issued_documents.invoices:a,entity.clients:a`, or use `fic auth login --full` for full access to everything. Running `fic auth login` again goes back to read-only.

Other ways to sign in:

- `fic auth login --with-token < token.txt` or `fic auth login --token-file PATH` with an access token from [secure.fattureincloud.it/api](https://secure.fattureincloud.it/api)
- `FIC_TOKEN=...` in CI, without storing anything
- `FIC_CLIENT_SECRET=... fic auth login --client-id ID` to use your own OAuth app (redirect URI `http://localhost:8511/callback`)
- `fic auth login --no-browser` to print the link without opening a browser

## Examples

```bash
# Latest invoices first
fic api list-issued-documents --type invoice --sort -date

# Every client, only id and name, in one command
fic api list-clients --all --jq '.data[] | {id, name}'

# Filter with the Fatture in Cloud query syntax
fic api list-clients --q "vat_number = 'IT01234567890'"

# Check a request without sending it
fic api create-issued-document --input @invoice.json --dry-run

# Send an e-invoice to SDI (asks for confirmation)
fic api send-e-invoice --document-id 99

# Any API path, raw
fic api /c/{company_id}/entities/clients --query per_page=5
```

Run `fic help api <operation>` for the flags, the permission and examples of each operation.

## Scripts and AI agents

Every command is built to be driven by scripts and agents:

- `--json` on every command prints machine-readable output on stdout; errors are one JSON object on stderr: `{"error": {"kind": "missing_scope", "message": "...", "hint": "...", "status": 403}}`
- `fic api` commands print JSON (indented on a terminal, compact in a pipe) and add `--jq`, `--all`, `--limit`, `--yaml`, `--minify` and `--dry-run` on writes
- `--no-input` (or `FIC_NO_INPUT=1`, or `CI`) never prompts: when input is needed fic fails with exit code 2 and the exact command to run
- Deletes, `fic api send-e-invoice`, `fic api schedule-email` and `fic einvoice import` ask for confirmation in a terminal and need `--yes` without one
- `fic auth status --json` and `fic doctor --json` describe the sign-in and the health of the installation without changing anything

Point your agent at this repository, or tell it:

> Install the CLI for Fatture in Cloud with `curl -fsSL https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.sh | sh`, then run `fic` and follow its instructions.

Once installed, everything an agent needs is built into the binary and always matches the installed version:

- `fic` prints a short overview: sign-in status, key commands, where to learn more
- `fic skill` prints the full usage guide (filters, pagination, workflows, errors, quotas); `fic skill --list` and `fic skill TOPIC` print the reference topics
- `fic skill install` installs the guide as a skill for Claude Code (`--target codex`, `--target gemini`, `--all` for the others); `fic upgrade` keeps installed copies up to date
- `fic help <command>` documents every command; `fic help exit-codes` and `fic help environment` list exit codes and environment variables

Signing in needs a person: the agent runs `fic auth login` and shows you the link and code it prints (with `--json`, one JSON line on stderr), you approve in the browser.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | Done |
| 1 | Failed: the API refused, network error, not found, confirmation declined |
| 2 | Usage: unknown command or flag, invalid value, or input needed without a terminal (the error names the flag to add, e.g. `--yes`) |
| 3 | Not signed in, sign-in expired, or a permission is missing (run the command in the hint) |
| 4 | The outcome is unknown: the connection was lost during a write, the API answered HTTP 408 or 5xx to a write, or the answer to a document created by `fic einvoice import` could not be read. Check in Fatture in Cloud before running it again |
| 5 | Partial: a batch where some items failed (report on stdout) |
| 130 | Interrupted (Ctrl-C) |
| 143 | Terminated (SIGTERM) |

### Environment variables

Settings are applied in this order: flag, environment, config file, default.

| Variable | Purpose |
|---|---|
| `FIC_TOKEN` | Access token to use instead of the stored sign-in (CI) |
| `FIC_COMPANY_ID` | Default company, instead of the one chosen with `fic company set` |
| `FIC_CONFIG_DIR` | Config folder (default `~/.config/fattureincloud-cli`, `%AppData%\fattureincloud-cli` on Windows) |
| `FIC_STATE_DIR` | State folder (default `~/.local/state/fattureincloud-cli`) |
| `FIC_CACHE_DIR` | Cache folder (default `~/.cache/fattureincloud-cli`) |
| `FIC_NO_KEYRING` | Store the sign-in in `auth.json` (0600) instead of the system keychain |
| `FIC_NO_INPUT` | Never prompt, like `--no-input` |
| `FIC_NO_UPDATE_CHECK` | Never check for a newer version |
| `FIC_CLIENT_ID`, `FIC_CLIENT_SECRET` | Use your own OAuth app for sign-in |
| `FIC_DEBUG` | Print debug details, like `--verbose` |

`NO_COLOR`, `FORCE_COLOR`, `CI`, `HTTPS_PROXY`, `NO_PROXY` and `BROWSER` are honored too. `fic config list` shows the settings and where each value comes from.

## XML e-invoice import

The official API does not ingest raw XML, so the CLI recreates documents through JSON APIs.

For issued XML imports, the recreated document is treated as an electronic invoice by default.

```bash
# Preview a single XML
fic einvoice import /absolute/path/to/fattura.xml --dry-run

# Preview a signed XML.p7m file
fic einvoice import /absolute/path/to/fattura.xml.p7m --dry-run

# Import a folder of XML files (direction is auto-detected from XML content)
fic einvoice import /absolute/path/to/xml-dir --yes
```

The import supports recap before creation, dry runs, `.xml` and `.xml.p7m` inputs (the XML inside a `.p7m` is imported, its signature is not verified), client/supplier matching, embedded attachment carry-over, automatic direction inference (issued/received/self-invoice), and structured mapping for supported e-invoice fields before falling back to `ei_raw`. If neither XML party matches the selected company, the import is rejected. The same document found twice in one run (for example an XML and its signed `.p7m`) is imported only once. With `--json` it prints a report with the outcome of every file (embedded attachments appear as name, size and sha256, not their content).

## API coverage

| Resource | Commands |
|---|---|
| Clients | list, get, create, modify, delete, info |
| Suppliers | list, get, create, modify, delete |
| Products | list, get, create, modify, delete |
| Issued documents | list, get, create, modify, delete, totals, email, transform, join |
| E-Invoices | send, verify XML, get XML, rejection reason |
| Received documents | list, get, create, modify, delete, totals, pending |
| Receipts | list, get, create, modify, delete, monthly totals |
| Taxes (F24) | list, get, create, modify, delete, attachments |
| Cashbook | list, get, create, modify, delete |
| Archive | list, get, create, modify, delete, attachments |
| Settings | payment accounts/methods, VAT types, tax profile, templates |
| Info | cities, countries, currencies, languages, categories, etc. |
| Webhooks | list, create, get, modify, delete, verify |
| User | info, companies |
| Companies | info, plan usage |

## Upgrading from fic 1.x

fic 2.0 is a rewrite in Go: same commands, same config folder, one native binary instead of the PHP application.

- **How to upgrade.** Run `fic upgrade`: the 1.x binary downloads the 2.0 binary for your platform and replaces itself. If you installed with Composer, run `composer global update 16bitsrl/fattureincloud-cli`: Composer installs a small launcher that downloads the native binary (checksum verified) to `~/.local/bin/fic` on first run and then hands every command to it. After that you can remove the Composer package with `composer global remove 16bitsrl/fattureincloud-cli`.
- **Command names use spaces.** `fic auth login`, `fic company set`, `fic api list-clients`, `fic clients search`, `fic einvoice import`, `fic skill install`. The 1.x names with a colon (`auth:login`, `api:list-clients`) and `install-skill` keep working until fic 3.0, with a reminder of the new name.
- **`--company-id` is optional.** Every command uses the default company.
- **The sign-in moves to the system keychain** the first time fic 2.0 runs; nothing to do. fic says so in one line: a fic 1.x still installed elsewhere is then signed out. Use `--with-token` (stdin) or `--token-file` instead of `--token VALUE`, which still works but is deprecated.
- **Behavior changes for scripts:** deletes and sends (`send-e-invoice`, `schedule-email`) need `--yes` without a terminal; errors go to stderr (one JSON object with `--json`); exit codes now go beyond 1 (see "Exit codes"); `fic auth status` exits 3 when nobody is signed in (with `--json` it still exits 0); `fic api` prints compact JSON when piped; the `fic einvoice import` confirmation defaults to No.

See `CHANGELOG.md` for the full list.

## Development

fic is written in Go (see `go.mod` for the version) with [cobra](https://github.com/spf13/cobra). The `fic api` commands are generated from the Fatture in Cloud OpenAPI description in `resources/openapi/fattureincloud.yaml`.

```bash
go build -o fic ./cmd/fic    # build
go test ./...                # run the tests
go vet ./...
gofmt -l cmd internal        # must print nothing
```

### Updating the OpenAPI spec

```bash
./bin/update-spec.sh              # latest from master
./bin/update-spec.sh v2.1.8       # specific tag
go generate ./internal/openapi    # regenerate internal/openapi/spec.json (update-spec.sh runs it when Go is installed)
```

Commit the YAML together with the regenerated `internal/openapi/spec.json`.

### Building release assets

```bash
bin/build-release.sh X.Y.Z        # every platform into dist/
FIC_BUILD_TARGETS="darwin/arm64" bin/build-release.sh X.Y.Z   # only some platforms
```

It writes the `fic_<os>_<arch>` archives, the raw binaries under the 1.x names (so `fic upgrade` in 1.x finds them), the Composer launcher and `checksums.txt`.

### Releasing a new version

1. Add a `## [X.Y.Z] - YYYY-MM-DD` section to `CHANGELOG.md` and commit it.
2. Run `bin/release.sh X.Y.Z` (`--no-push` to try it without pushing). It needs the GitHub CLI (`gh`) signed in.

The script checks that the tree is clean, the tag is new and the changelog has the section; runs gofmt, go vet and go test; builds for this machine and checks the version; stamps the version into the Composer launcher (`builds/fic`) and the skill metadata, commits "Release vX.Y.Z", tags and pushes. The tag starts the release workflow, which builds every platform, attests the provenance of `checksums.txt` and publishes the GitHub release with the changelog section as notes. The script waits for it and checks that the release has every asset listed in `checksums.txt`; for 2.0.0 only then it pushes the Composer bridge tag `v1.5.0`. `bin/release.sh X.Y.Z --finish` repeats this last step for a tag already pushed.

## Credits

- Built with [cobra](https://github.com/spf13/cobra), [gojq](https://github.com/itchyny/gojq) and [go-keyring](https://github.com/zalando/go-keyring)
- API by [Fatture in Cloud](https://developers.fattureincloud.it)
- Made by [Mattia Trapani](https://github.com/zupolgec) at [16bit S.r.l.](https://16bit.it)

## License

The MIT License (MIT). Please see [LICENSE.md](LICENSE.md) for more information.
