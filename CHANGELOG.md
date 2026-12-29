# Changelog

All notable changes to this project will be documented in this file.

The format is based on Keep a Changelog, and this project follows Semantic Versioning from `1.0.1` onward.

## [2.0.2] - 2026-12-29

### Fixed

- On Windows the installer and `fic upgrade` wait up to 10 seconds when another program, such as an antivirus, is using the file to replace, instead of stopping with an error.

## [2.0.1] - 2026-12-18

### Fixed

- A sign-in made with fic 1.x while fic 2.0 was renewing its own is never overwritten by the renewal.
- Commands started together with an expiring sign-in renew it once instead of once each.
- If fic 1.x signs in while fic 2.0 moves its sign-in to the keychain, the error says what to do instead of an internal message.
- `fic auth logout` and `fic config reset` stop with an error when the keychain refuses to remove a release candidate sign-in, instead of leaving it there.
- Signing in again after using a 2.0 release candidate removes its old keychain entry.

## [2.0.0] - 2026-12-17

fic 2.0 is a rewrite: one native binary (about 12 MB) that starts in a few milliseconds instead of half a second, with the same commands, the same config folder and the same API coverage. Upgrade with `fic upgrade`; Composer users with `composer global update 16bitsrl/fattureincloud-cli` (then, to drop PHP, `composer global remove 16bitsrl/fattureincloud-cli` and the one-line installer).

If you tested a 2.0 release candidate with the sign-in in the system keychain, sign in again with `fic auth login`: those sign-ins shared one keychain entry among folders, so fic 2.0 cannot tell whose tokens it holds. Sign-ins made with fic 1.x, and release candidate sign-ins stored in a file, keep working.

### Breaking

- Deletes, `fic api send-e-invoice` and `fic api schedule-email` ask for confirmation, and without a terminal they need `--yes`: scripts that delete or send must add it
- Errors go to stderr instead of stdout; with `--json` they are one JSON object: `{"error": {"kind", "message", "hint", "status"}}`
- Exit codes go beyond 1: 2 for usage errors or input needed without a terminal, 3 for sign-in or missing permissions, 4 when the outcome of a write is unknown, 5 for a partial batch, 130 and 143 when interrupted (`fic help exit-codes`)
- An unknown command or subcommand (`fic auth bogus`, `fic einvoice bogus`) is a usage error (exit 2, one JSON error with `--json`) instead of printing the help
- `fic auth status` exits 3 when nobody is signed in (with `--json` it still exits 0: check `authenticated`)
- `fic api` prints compact JSON when the output is piped (indented on a terminal); `--minify` forces compact output everywhere
- The `fic einvoice import` confirmation now defaults to No

### Added

- Command names with spaces: `fic auth login`, `fic company set`, `fic api list-clients`, `fic clients search`, `fic einvoice import`, `fic skill install`
- `--company-id` is optional on every command: the default company (`fic company set` or `FIC_COMPANY_ID`) is used
- The sign-in is stored in the system keychain (macOS Keychain, Windows Credential Manager, Secret Service on Linux); `FIC_NO_KEYRING=1` keeps it in `auth.json` readable only by you, and then the keychain is never touched: a sign-in already in the keychain counts as signed out, with the command to sign in again, and `fic auth logout` leaves it there (exit 3). Where the keychain cannot be used, `fic auth login` in a terminal offers to store the sign-in in that file; without a terminal it stops before showing the sign-in link, with the command to run with `FIC_NO_KEYRING=1`; a 1.x sign-in being moved stays in its file. A sign-in stored in the file stays there when you add permissions with `fic auth grant`. Each config folder (`FIC_CONFIG_DIR`, `XDG_CONFIG_HOME`) has its own sign-in, the same whether reached directly or through a link. The 1.x sign-in moves there on first run, with a one-line notice: fic 1.x, if still installed, is then signed out (`fic doctor` and `fic auth status` read it where it is and change nothing)
- `fic auth login --with-token` (token on stdin) and `--token-file PATH`; `FIC_TOKEN` uses a token without storing anything (CI)
- `--json` on every command, `--no-input` (also `FIC_NO_INPUT=1` or `CI`) to never prompt, `--quiet`, `--verbose` (tokens redacted), `--color`
- `fic api` options: `--jq` (built-in jq filter: strings raw like `gh api`, JSON values with `--json`, nothing printed when the filter fails), `--all` (every page merged), `--limit N` (1 or more), `--yaml`, `--minify`, `--headers` (`--yaml` and `--headers` cannot be combined with `--json`), `--dry-run` on writes, `--field key=value`, `--input @file` or `@-`
- `fic api list [filter]` and raw requests to any path: `fic api /c/{company_id}/... -X METHOD -d @body.json --query key=value`
- `fic company list` lists your companies with the default one marked, including the companies an accountant account manages; `--json` prints one flat list, without access tokens, where each company has `"is_default"` and `"controlled_by"` (the id of the accountant company that manages it, or null). `fic company set`, the company choice of `fic auth login` and `fic doctor` use the same list
- `fic doctor` checks the installation, the sign-in, the connection and the clock without changing anything (`--json` for agents)
- `fic config get|set|unset|list|path|reset` shows and changes the settings; `fic config set updates off` turns off the update notice
- `fic skill install` installs the agent skill for Claude Code, Codex (`--target codex`), Gemini CLI (`--target gemini`) or all of them (`--all`), in your home folder or the current project (`--project`); `fic upgrade` refreshes installed copies you did not edit (`fic skill update` does it by hand)
- `fic version --json`, `fic help exit-codes`, `fic help environment`, shell completions (`fic completion bash|zsh|fish|powershell`, also in the release archives)
- `fic einvoice import --json` prints a report with the outcome of every file (`schema_version` 1); exit code 5 when some documents were imported and others failed (1 when none was imported), 4 when the outcome of one is unknown
- Release archives `fic_<os>_<arch>.tar.gz` (`.zip` on Windows) for macOS, Linux and Windows on amd64 and arm64, with provenance attestation of `checksums.txt`
- `install.sh` and `install.ps1` also verify the build provenance with `gh attestation verify` when the GitHub CLI is installed and signed in: a file GitHub did not build stops the installation; when gh cannot check (too old, offline, API error) they say why and rely on the verified checksum

### Changed

- The 1.x names with a colon (`auth:login`, `api:list-clients`, `install-skill`) keep working until fic 3.0, with a reminder of the new name
- `fic upgrade` from 1.x installs the 2.0 binary; with Composer, `builds/fic` is now a small launcher that installs the native binary (checksum verified) and runs it; with `--json` it prints no notices and reports a failure as one JSON error, and it downloads only over https, redirects included. The 1.x `fic` PHAR download replaces itself with the native fic only when it is an executable file not named `*.phar`; named `*.phar` (run as `php fic.phar`) or not executable, it stays a launcher, installs the native fic in `~/.local/bin/fic` (in `~/.local/share/fic/bin/fic` when the launcher is `~/.local/bin/fic` itself) and says where on its first run
- The default company is used when `--company-id` is missing, so commands no longer fail asking for it
- `fic api list-user-companies` (and `fic api /user/companies`, also with a query, a fragment, a trailing slash or after a redirect) prints every company `access_token` as `"[redacted]"`, in error answers too: the rest of the answer is unchanged
- Settings, state and cache follow the usual folders: state (update check, installed skills) in `~/.local/state/fattureincloud-cli`; on Windows the config moves to `%AppData%\fattureincloud-cli` by itself (when it cannot, fic says so with both folders)
- `fic einvoice import` searches each client or supplier once per run instead of once per file, stops as soon as the VAT number or tax code matches exactly, and loads its settings in parallel: a folder of 20 invoices from one supplier needs 4 to 6 requests to check instead of 63
- The update check runs in a separate background process: it never delays a command and finishes even when the command ends first. It also runs for `fic api` commands (except `fic api list`), never for `fic doctor` and `fic auth status`, which change nothing; Composer installs are told to run `composer global require 16bitsrl/fattureincloud-cli:^2`
- A fic built from source (`go build`, `go install`) reports version `dev` and never upgrades itself: install a release instead
- `fic einvoice import` unpacks signed `.p7m` files without OpenSSL and does not verify their signature: 1.x rejected a file whose content had been changed after signing, 2.0 imports it

### Deprecated

- `fic auth login --token VALUE`: it leaves the token in your shell history. Use `--with-token` (stdin), `--token-file` or `FIC_TOKEN`
- `fic auth login --client-secret VALUE`: use `FIC_CLIENT_SECRET` or `--client-secret-stdin`

### Removed

- The PHP application and the PHAR: fic no longer needs PHP (only the Composer launcher does, to install the native binary)

### Fixed

- When the API asks to slow down (429, or 403 with `Retry-After`), fic waits and retries for up to two minutes; reads are retried after network errors and server errors
- A write (create, edit or delete) that loses the connection, or gets a server error (5xx), is never retried automatically: fic reports the outcome as unknown (exit code 4) instead of risking a duplicate. Edits and deletes are no longer repeated either: a delete whose answer was lost used to be reported as not found (exit code 1)
- Without a network (connection refused, unknown host) a command fails in about half a second instead of retrying for 13 seconds; errors found before sending anything (an unreadable file, an access token refused over plain http) are reported at once
- `--all` and `--limit` read up to four pages at a time (about four times faster on long lists), and fail (exit code 1) instead of printing part of the list when a page comes back empty before the last one, answers another page number than the one asked, is not a list, or the list has more than 10000 pages
- `fic clients|suppliers|products search` sends its queries (name, VAT number, tax code) at the same time: about three times faster
- `fic einvoice import` imports a document found twice in the same run (a copy under another name, or an XML and its signed `.p7m`) only once: the later file is skipped, with error kind `duplicate` in the `--json` report. The counterparty is its VAT number when there is one (else its tax code, else its name), so a copy that adds the optional tax code is still the same document; copies that disagree on the total, the currency or the tax code are all skipped with error kind `review_needed`
- Secrets typed at a terminal (`--with-token`, `--client-secret-stdin`) are no longer shown on screen; with prompts off (`--no-input`, `FIC_NO_INPUT`, `CI`, `--json`) fic does not wait for one at the terminal but exits 2 with the command that reads it from a file
- A server error (5xx) or rate limit (429) while signing in or renewing the sign-in exits 1 (`api_error` or `rate_limited`: try again) instead of 3 (sign in again), and `fic auth login` keeps waiting for the approval through it
- When renewing the sign-in after a 401 fails for another reason (keychain, network, server error), fic reports that error instead of "The sign-in expired" (exit 3)
- API and sign-in requests no longer follow a redirect to another site (they fail with exit code 1), so neither a token nor the sign-in credentials sent in a request body can reach it; sign-in credentials are sent only over https (or to this computer)
- A request refused because the sign-in expired is repeated with a renewed token only when it belongs to the same sign-in: if someone signed in again meanwhile (`fic auth login` or `fic auth grant` in another terminal, maybe with another account), fic stops with exit code 3 instead of repeating it under the new sign-in; this holds for a sign-in made with fic 1.x or a release candidate too
- `fic config reset` exits 1 when it cannot remove the sign-in from the keychain (it used to report success and leave it there; with `--json` the error lists the moved files in `moved`), waits for another fic that is saving the settings or the sign-in, and never overwrites a backup made in the same second
- `fic doctor` with an expired token that can be renewed warns that it is renewed on the next command (`token_expiry` is `warn`, exit code 0) instead of sending it, failing the `api` check and saying to sign in again
- Deletes and sends check the sign-in before asking for confirmation: without one they exit 3 (sign in) instead of 2 (add `--yes`)
- `fic api` after a write (create, edit, delete) whose answer cannot be printed (not JSON, invalid JSON, a failing `--jq`) says the request succeeded and not to send it again, with the answer in `response` of the `--json` error; it used to suggest running the command again. With `--headers`, nothing is printed when `--jq` fails
- With `FIC_TOKEN` set, `fic --json` and `fic auth status --json` report `"token_from": "FIC_TOKEN"` and leave the stored user, permissions, expiry and `credential_store` null (since 2.0.0-rc.2 they showed the stored sign-in); `fic --json` reports the company in `FIC_COMPANY_ID`
- `fic einvoice import` and `fic clients|suppliers|products search` refuse `--company-id 0` or a negative id (exit 2) instead of using the default company
- `fic einvoice import` reports a document as `unknown` (exit 4, check before importing it again) when the answer to its creation is not the API's (for example a proxy login page, something after the JSON, or no document id), instead of `completed` with no id
- `fic einvoice import` reads VAT types and payment methods from the documented `/info` lists when the `/settings` paths used since 1.0.1 answer 404 or 405
- `fic einvoice import` reads XML files declared as `windows-1252` or `iso-8859-15` correctly: `€`, typographic quotes and dashes were turned into control characters
- `fic einvoice import` no longer takes a party with a similar name but a different VAT number or tax code for your company or for an existing client or supplier (both 1.x and 2.0 did); VAT numbers are compared without the country prefix when one side has none (two different countries never match), and a client or supplier whose VAT number or tax code matches is chosen over one that only has the same name and identifiers typed in lower case are no longer ignored
- `fic einvoice import` of a self-invoice where your company is the buyer (TD16-TD19 reverse charge and the other self-invoice types) uses the seller as counterparty, looked up among the suppliers and sent with its data from the XML; 1.x and 2.0 sent your own company as the counterparty
- `fic einvoice import` imports a line with a discount or surcharge (`ScontoMaggiorazione`) at its effective unit price (line total / quantity) and says so in the plan, from a difference of one cent: 1.x and 2.0 sent the undiscounted price, so the created document did not match the XML total
- The `fic einvoice import --json` report lists embedded attachments as name, size and sha256 (in `documents[].attachments`; `[omitted]` in the payload's `ei_raw`) instead of repeating their base64 content three times, and never shows the attachment upload token

## [2.0.0-rc.2] - 2026-12-17

Release candidate of fic 2.0, for testing: `fic upgrade` and the update notice of 1.x do not offer it. Install it with `curl -fsSL https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/go-rewrite/install.sh | FIC_VERSION=2.0.0-rc.2 sh` (or `fic upgrade 2.0.0-rc.2` from 2.x). The changes are listed under 2.0.0 below.

If you tested an earlier release candidate with `FIC_CONFIG_DIR` (or `XDG_CONFIG_HOME`) pointing at another folder, sign in again there with `fic auth login`: each folder now keeps its own sign-in, and one saved by an earlier release candidate outside the standard folder cannot be told apart from another folder's.

## [1.4.2] - 2026-12-17

### Fixed

- API commands no longer slow down on large responses: a list of 93 detailed invoices with HTML notes took 85 seconds, now about 2
- API responses are printed exactly as received: text that looked like console markup, such as `<info>`, `<fg=red>` or `\<`, was changed or removed

## [1.4.1] - 2026-11-12

### Fixed

- Self-invoices, work reports and supplier orders can be used again: `auth:grant` and `--full` now ask for `issued_documents.self_invoices`, `issued_documents.work_reports` and `issued_documents.supplier_orders`, and API commands check them for the `self_own_invoice`, `self_supplier_invoice`, `work_report` and `supplier_order` types

## [1.4.0] - 2026-10-13

### Added

- `fic upgrade` installs the latest version (or `fic upgrade X.Y.Z` a specific one) after verifying its checksum; `--check` only reports whether a newer version is available
- Once a day fic tells on stderr when a newer version is available; `FIC_NO_UPDATE_CHECK=1` (or `CI`) turns it off

## [1.3.0] - 2026-10-13

### Added

- `auth:grant --full` asks for full access to everything on top of the current permissions, without choosing the company again

## [1.2.0] - 2026-10-13

### Added

- `install.sh` (`curl | sh`) and `install.ps1` (`irm | iex`) install the static binary with checksum verification, no PHP or Composer needed
- `fic` without arguments (and `fic --help`) now prints an agent-oriented overview: sign-in status, key commands, where to find docs
- `fic skill` prints the bundled usage guide; `fic skill --list` and `fic skill TOPIC` print the reference topics
- `auth:login --no-browser` and `--timeout=` options
- Token refresh works without a client secret for device code logins
- Incremental permissions: `fic auth:grant SCOPE...` adds OAuth scopes on top of the current ones; `auth:login --grant=` and `--full` choose them at sign-in
- API commands check the granted scopes before calling the API and print the `fic auth:grant` to run when one is missing
- `auth:status` shows the granted scopes
- `llms.txt` and an AGENTS.md section pointing agents to the binary installer

### Changed

- `auth:login` now signs in with the built-in OAuth app by default using the device code flow: the user opens a link and enters a short code. No client secret ships with the binary and no local port is needed, so it also works over SSH and in containers. `--token` and `--client-id`/`--client-secret` (authorization code flow) remain available
- `auth:login` asks for read-only access by default instead of full access to everything
- Without a terminal, `auth:login` lists the companies and suggests `fic company:set` instead of prompting
- The ASCII banner is no longer printed when output is not a terminal
- The project is now presented as "CLI for Fatture in Cloud", following the Fatture in Cloud brand guidelines

## [1.1.0] - 2026-06-11

### Added

- `einvoice:import --exchange-rate=` option for non-EUR documents in non-interactive runs (`--yes`/`--json`)
- Expired OAuth access tokens are now refreshed automatically before API calls when client credentials are stored (`expires_at` is tracked in `auth.json`)
- OAuth login now also requests the `receipts`, `emails:r`, `calendar`, and `stock` scopes
- Failed attachment uploads during XML import are now reported instead of being silently skipped

### Changed

- `einvoice:import --json` without `--dry-run` now actually imports (requires `--yes`) and outputs plan plus results; previously it always behaved as a dry run
- Removed the spec normalization layer: `spatie/laravel-openapi-cli` >= 1.1 merges path-level parameters natively (upstreamed in spatie/laravel-openapi-cli#3)
- `clients:search` / `suppliers:search` / `products:search` now report the merged result count instead of a misleading `total`
- `XDG_CONFIG_HOME` is now respected for the config directory location on Unix-like systems

### Fixed

- Single quotes in XML import entity-matching queries are now escaped by doubling them, as required by the Fatture in Cloud query syntax (backslash escaping was rejected by the API)
- `clear-cache` now clears the spec cache directory it documented (`~/.config/fattureincloud-cli/cache`)
- The browser is now opened correctly on Windows during OAuth login
- Folder XML imports no longer refetch the company list once per file
- Temporary files created for `.p7m` extraction and attachment uploads are now cleaned up
- The payment-mismatch warning no longer claims amounts were omitted for multi-installment imports
- Year-first invoice numbers (for example `2026/15`) now produce a warning about the number/numeration split

## [1.0.3] - 2026-04-26

> Note: this entry was added retroactively. The `v1.0.3` tag was created manually without the release script, so the repository at that tag still reports `1.0.2` in `VERSION`, `builds/fic`, and the skill metadata; the published release assets are versioned correctly because CI builds from the tag name.

### Fixed

- EUR invoices are no longer given a spurious `currency` block in the import payload
- Mismatches between the XML payment total and the document total are detected and reported, letting Fatture in Cloud auto-calculate single-payment amounts

### Added

- Interactive exchange-rate prompt for non-EUR XML imports

## [1.0.2] - 2026-03-22

### Changed

- Removed `--direction` option from `einvoice:import`; direction is now auto-detected from XML content by comparing seller/buyer fiscal codes against the selected company
- Self-invoice document types (TD16-TD23, TD28, TD29) are correctly classified as `issued` when both parties match the company

### Added

- Added reverse charge lifecycle documentation to skill workflows (TD01 N6.x -> TD16 self-invoice -> SDI round-trip)
- Added Natura N6.x and self-invoice TD type reference tables to skill docs

### Fixed

- Code formatting fixes via Pint (BuildCommand, XmlInvoiceMapper, config/app.php)

## [1.0.1] - 2026-03-20

### Added

- Added `einvoice:import` to import one XML file or a whole folder of fattura elettronica XML files with recap and dry run
- Added structured skill references for API filtering, sorting, pagination, FAQ guidance, troubleshooting, quotas, and XML import
- Added tests and fixtures for the XML import workflow
- Added support for signed `.xml.p7m` e-invoices, procurement references, fiscal blocks, and attachment carry-over during import

### Changed

- Renamed generated API commands from `fic:*` to `api:*`, so commands are now used as `fic api:...`
- Updated the README and bundled skill docs to focus more clearly on the skill, static binaries, and practical usage patterns
- Bumped the release version to `1.0.1`

### Fixed

- Improved handling of rate limits and quota-related API errors, especially when `Retry-After` is returned
- Preserved e-invoice XML-specific details through `ei_raw` when recreating documents via the API
- Fixed XML imports so FatturaPA issued documents are recreated as electronic invoices by default instead of plain non-electronic invoices
- Improved XML import recognition so the dry run shows whether the selected company was recognized, whether a client or supplier was matched, and how much fiscal metadata was mapped structurally
