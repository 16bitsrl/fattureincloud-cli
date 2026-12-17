package authcmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/term"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/auth"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

type loginOptions struct {
	grants            []string
	full              bool
	clientID          string
	clientSecretStdin bool
	clientSecret      string // hidden, deprecated
	noBrowser         bool
	port              int
	timeout           int
	withToken         bool
	tokenFile         string
	token             string // hidden, deprecated
}

func addBrowserFlags(cmd *cobra.Command, o *loginOptions) {
	f := cmd.Flags()
	f.BoolVar(&o.noBrowser, "no-browser", false, "Print the sign-in link without opening a browser (also FIC_NO_BROWSER=1)")
	f.IntVar(&o.port, "port", auth.DefaultCallbackPort, "`PORT` of the browser callback for your own OAuth app (must match its redirect URL)")
	f.IntVar(&o.timeout, "timeout", 300, "`SECONDS` to wait for the browser callback of your own OAuth app")
}

func loginCmd(a *app.App) *cobra.Command {
	o := &loginOptions{}
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Sign in to Fatture in Cloud (read-only unless you ask for more)",
		Long: `Sign in to Fatture in Cloud.

fic shows a link and a short code: open the link, sign in to Fatture in
Cloud if needed, type the code and approve. fic waits until you do, saves
the sign-in in the system keychain and chooses your default company.
Where the keychain cannot be used, it offers to store the sign-in in a file
readable only by you; without a terminal it stops before showing the link:
run it with FIC_NO_KEYRING=1 to use the file.

By default fic can only read your data. Add write permissions now with
--grant or --full, or later when a command asks for them with:
fic auth grant SCOPE.

Already have an access token (from https://secure.fattureincloud.it/api)?
Pass it on stdin with --with-token or in a file with --token-file. In CI,
set FIC_TOKEN instead of signing in.

Using your own OAuth app: pass --client-id and its secret in
FIC_CLIENT_SECRET or on stdin with --client-secret-stdin. fic then opens the
browser and waits for the redirect on http://localhost:8511/callback.

AI agents cannot finish a sign-in by themselves: run the command, show the
person the link and the code, and wait while they approve it in their
browser. With --json the link and code are one JSON line on stderr:
{"verification_uri": "...", "user_code": "...", "expires_in": 300}`,
		Example: `  fic auth login
  fic auth login --grant issued_documents.invoices:a,entity.clients:a
  fic auth login --full
  fic auth login --with-token < token.txt
  fic auth login --token-file ~/fic-token.txt
  FIC_CLIENT_SECRET=... fic auth login --client-id YOUR_CLIENT_ID`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLogin(cmd.Context(), cmd, a, o)
		},
	}
	f := cmd.Flags()
	f.StringSliceVar(&o.grants, "grant", nil, "Extra permission `SCOPE` besides read-only access, e.g. issued_documents.invoices:a (repeat or comma separate)")
	f.BoolVar(&o.full, "full", false, "Ask for full access to everything instead of read-only")
	f.BoolVar(&o.withToken, "with-token", false, "Read an access token from stdin instead of signing in with the browser")
	f.StringVar(&o.tokenFile, "token-file", "", "Read an access token from the file at `PATH`")
	f.StringVar(&o.clientID, "client-id", "", "Use your own OAuth app with this client `ID` instead of the built-in one")
	f.BoolVar(&o.clientSecretStdin, "client-secret-stdin", false, "Read the secret of your own OAuth app from stdin (or set FIC_CLIENT_SECRET)")
	addBrowserFlags(cmd, o)
	f.StringVar(&o.token, "token", "", "Deprecated: use --with-token or --token-file (`TOKEN`)")
	f.StringVar(&o.clientSecret, "client-secret", "", "Deprecated: use FIC_CLIENT_SECRET or --client-secret-stdin (`SECRET`)")
	_ = f.MarkHidden("token")
	_ = f.MarkHidden("client-secret")
	return cmd
}

func grantCmd(a *app.App) *cobra.Command {
	o := &loginOptions{}
	cmd := &cobra.Command{
		Use:   "grant [SCOPE...]",
		Short: "Add permissions to the current sign-in",
		Long: `Add permissions on top of the ones you already have, e.g. when a command
says a permission is missing. You approve the new permissions the same way
as at sign-in (link and code); the default company does not change.

Permissions end in :r (read) or :a (full access). Run fic auth status to see
the current ones; an unknown name lists the valid ones.`,
		Example: `  fic auth grant issued_documents.invoices:a
  fic auth grant entity.clients:a entity.suppliers:a
  fic auth grant --full`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGrant(cmd.Context(), cmd, a, o, args)
		},
	}
	cmd.Flags().BoolVar(&o.full, "full", false, "Ask for full access to everything")
	addBrowserFlags(cmd, o)
	return cmd
}

// --- login ------------------------------------------------------------------

func runLogin(ctx context.Context, cmd *cobra.Command, a *app.App, o *loginOptions) error {
	tokenSources := 0
	for _, set := range []bool{o.withToken, o.tokenFile != "", o.token != ""} {
		if set {
			tokenSources++
		}
	}
	if tokenSources > 1 {
		return app.UsageError("Run: fic auth login --with-token < token.txt", "Use only one of --with-token and --token-file.")
	}
	if tokenSources == 1 && (len(o.grants) > 0 || o.full || o.clientID != "") {
		return app.UsageError("Run: fic auth login --with-token < token.txt", "--grant, --full and --client-id do not apply to an access token: its permissions are set where it was created.")
	}
	if o.withToken && o.clientSecretStdin {
		return app.UsageError("Set the secret in FIC_CLIENT_SECRET instead.", "--with-token and --client-secret-stdin cannot both read stdin.")
	}
	if o.clientSecretStdin && o.clientID == "" {
		return app.UsageError("Run: fic auth login --client-id YOUR_CLIENT_ID --client-secret-stdin", "--client-secret-stdin needs --client-id.")
	}
	if tokenSources == 1 {
		return loginWithToken(ctx, cmd, a, o)
	}

	extra, err := parseScopes(o.grants)
	if err != nil {
		return err
	}
	base := auth.ReadOnlyScopes()
	if o.full {
		base = auth.FullScopes()
	}
	scopes := auth.MergeScopes(base, extra)

	clientID, secret, custom := auth.ClientID(a), "", false
	if o.clientID != "" && o.clientID != auth.DefaultClientID {
		clientID, custom = o.clientID, true
	}
	switch {
	case o.clientSecret != "":
		a.Warn("--client-secret is deprecated and leaves the secret in your shell history: use FIC_CLIENT_SECRET or --client-secret-stdin.")
		secret = o.clientSecret
	case o.clientSecretStdin:
		if secret, err = readSecret(a, "Paste the client secret and press Enter: ", fixCommand(cmd, nil)+" < secret.txt"); err != nil {
			return err
		}
	case custom || a.Env("FIC_CLIENT_ID") != "":
		secret = a.Env("FIC_CLIENT_SECRET")
	}

	// Without a terminal there is no way to choose a file later: stop before
	// the person approves a sign-in that could not be saved.
	if !a.Interactive() {
		st, err := a.Store()
		if err != nil {
			return err
		}
		if err := st.KeyringUsable(); err != nil {
			e := keychainUnavailable(cmd, nil, err)
			e.Message = "The system keychain is not available, so the sign-in could not be saved: nothing was started."
			return e
		}
	}
	tok, err := authorize(ctx, a, o, clientID, secret, scopes)
	if err != nil {
		return err
	}
	user := fetchUserOrWarn(ctx, a, tok.AccessToken)
	storedSecret := ""
	if custom {
		storedSecret = secret
	}
	store, err := saveSession(ctx, cmd, nil, a, config.StoreKeyring, func(s *config.Session) {
		s.AccessToken = tok.AccessToken
		s.RefreshToken = tok.RefreshToken
		s.ClientSecret = storedSecret
		s.TokenType = orDefault(tok.TokenType, "bearer")
		s.ExpiresAt = expiresAt(a, tok.ExpiresIn)
		s.ClientID = clientID
		s.UserName, s.UserEmail = user.Name, user.Email
		s.Scopes = scopes
	})
	if err != nil {
		return err
	}
	return finishLogin(ctx, a, tok.AccessToken, user, scopes, store, true)
}

func loginWithToken(ctx context.Context, cmd *cobra.Command, a *app.App, o *loginOptions) error {
	var token string
	switch {
	case o.token != "":
		a.Warn("--token is deprecated and leaves the token in your shell history: use --with-token (stdin) or --token-file.")
		token = o.token
	case o.tokenFile != "":
		data, err := os.ReadFile(o.tokenFile)
		if err != nil {
			return app.UsageError("Check the path, or pass the token on stdin with --with-token.", "Cannot read %s: %v", o.tokenFile, errors.Unwrap(err))
		}
		token = strings.TrimSpace(string(data))
	default:
		var err error
		if token, err = readSecret(a, "Paste the access token and press Enter: ", fixCommand(cmd, nil)+" < token.txt"); err != nil {
			return err
		}
	}
	if token == "" {
		return app.UsageError("Run: fic auth login --with-token < token.txt", "The token is empty.")
	}
	a.Status("Checking the token...")
	user, err := auth.FetchUser(ctx, a, token)
	if err != nil {
		return err
	}
	store, err := saveSession(ctx, cmd, nil, a, config.StoreKeyring, func(s *config.Session) {
		s.AccessToken = token
		s.RefreshToken = ""
		s.ClientSecret = ""
		s.TokenType = "bearer"
		s.ExpiresAt = 0
		s.ClientID = ""
		s.UserName, s.UserEmail = user.Name, user.Email
		// The permissions of a manual token are unknown: the API decides.
		s.Scopes = nil
	})
	if err != nil {
		return err
	}
	return finishLogin(ctx, a, token, user, nil, store, true)
}

// --- grant ------------------------------------------------------------------

func runGrant(ctx context.Context, cmd *cobra.Command, a *app.App, o *loginOptions, args []string) error {
	if len(args) == 0 && !o.full {
		return app.UsageError("Run: fic auth grant issued_documents.invoices:a (or --full for full access to everything)", "Name the permissions to add, or use --full.")
	}
	extra, err := parseScopes(args)
	if err != nil {
		return err
	}
	if o.full {
		extra = append(extra, auth.FullScopes()...)
	}
	st, err := a.Store()
	if err != nil {
		return err
	}
	cur, err := st.Session()
	if err != nil {
		return app.ConfigError(err)
	}
	if !cur.SignedIn() {
		return app.NotSignedInFor(cur)
	}
	current := cur.Scopes
	if current == nil {
		current = auth.ReadOnlyScopes()
	}
	scopes := auth.MergeScopes(current, extra)

	clientID := cur.ClientID
	if clientID == "" {
		clientID = auth.ClientID(a)
	}
	secret := cur.ClientSecret
	if secret == "" {
		secret = auth.BuiltInSecret(a, clientID)
	}
	tok, err := authorize(ctx, a, o, clientID, secret, scopes)
	if err != nil {
		return err
	}
	user := fetchUserOrWarn(ctx, a, tok.AccessToken)
	// Keep the tokens where they are (a file chosen earlier stays a file).
	store, err := saveSession(ctx, cmd, args, a, "", func(s *config.Session) {
		s.AccessToken = tok.AccessToken
		s.RefreshToken = tok.RefreshToken
		s.ClientSecret = cur.ClientSecret
		s.TokenType = orDefault(tok.TokenType, "bearer")
		s.ExpiresAt = expiresAt(a, tok.ExpiresIn)
		s.ClientID = clientID
		// The approval may come from another account: never keep the
		// previous name when the new one is unknown.
		s.UserName, s.UserEmail = user.Name, user.Email
		s.Scopes = scopes
	})
	if err != nil {
		return err
	}
	return finishLogin(ctx, a, tok.AccessToken, user, scopes, store, false)
}

// --- shared steps -----------------------------------------------------------

// authorize runs the authorization code flow when there is a client secret
// (own OAuth app), the device code flow otherwise.
func authorize(ctx context.Context, a *app.App, o *loginOptions, clientID, secret string, scopes []string) (*auth.TokenResponse, error) {
	open := shouldOpenBrowser(a, o.noBrowser)
	if secret != "" {
		if o.port < 0 || o.port > 65535 {
			return nil, app.UsageError("Pass --port 8511 (the port of the redirect URL of your OAuth app).", "--port must be between 0 and 65535.")
		}
		flow := &auth.CodeFlow{
			A: a, ClientID: clientID, ClientSecret: secret, Scopes: scopes,
			Port: o.port, Timeout: time.Duration(max(o.timeout, 1)) * time.Second,
			Show: func(u string) {
				if a.JSON {
					writeJSONLine(a.Err, map[string]any{"authorization_url": u, "timeout_seconds": max(o.timeout, 1)})
				} else {
					fmt.Fprintf(a.Err, "Open this link to sign in to Fatture in Cloud:\n\n  %s\n\n", u)
					fmt.Fprintf(a.Err, "Waiting up to %ds for the browser...\n", max(o.timeout, 1))
				}
				if open {
					if err := a.OpenBrowser(u); err != nil {
						a.Debugf("could not open the browser: %v", err)
					}
				}
			},
		}
		return flow.Run(ctx)
	}

	d, err := auth.StartDevice(ctx, a, clientID, scopes)
	if err != nil {
		return nil, err
	}
	if a.JSON {
		writeJSONLine(a.Err, map[string]any{
			"verification_uri": d.VerificationURI,
			"user_code":        d.UserCode,
			"expires_in":       d.ExpiresIn,
		})
	} else {
		// Always printed, even with --quiet: the person needs it to sign in.
		fmt.Fprintf(a.Err, "To sign in, open this page and enter the code:\n\n  %s\n  Code: %s\n\n", d.VerificationURI, d.UserCode)
		fmt.Fprintf(a.Err, "Waiting for your approval (the code expires in %s)...\n", humanSeconds(d.ExpiresIn))
		a.Hint("Have an access token instead? Run: fic auth login --with-token < token.txt")
	}
	if open {
		u := d.VerificationURIComplete
		if u == "" {
			u = d.VerificationURI
		}
		if err := a.OpenBrowser(u); err != nil {
			a.Debugf("could not open the browser: %v", err)
		}
	}
	return (&auth.DevicePoller{A: a, ClientID: clientID, Code: d}).Poll(ctx)
}

// shouldOpenBrowser: only when someone is at a terminal and nothing asked
// not to. The link is always printed anyway.
func shouldOpenBrowser(a *app.App, noBrowser bool) bool {
	if noBrowser || a.EnvBool("FIC_NO_BROWSER") || a.NoInput || a.EnvBool("FIC_NO_INPUT") || a.Env("CI") != "" {
		return false
	}
	return a.InTTY || a.ErrTTY
}

func fetchUserOrWarn(ctx context.Context, a *app.App, token string) *auth.User {
	user, err := auth.FetchUser(ctx, a, token)
	if err != nil {
		a.Warn("Signed in, but could not read your name and email: %s", app.AsError(err).Message)
		return &auth.User{}
	}
	return user
}

// saveSession stores the sign-in under the credential lock, keeping the
// fields of auth.json this binary does not know: in storeKind, or where the
// tokens are now when storeKind is "". When the keychain is not available it
// offers (interactive) or suggests (otherwise) a file instead. args are the
// arguments of cmd, for the hints.
func saveSession(ctx context.Context, cmd *cobra.Command, args []string, a *app.App, storeKind string, apply func(*config.Session)) (string, error) {
	st, err := a.Store()
	if err != nil {
		return "", err
	}
	save := func(storeKind string) (string, error) {
		lock, err := st.LockAuth()
		if err != nil {
			return "", err
		}
		defer lock.Unlock()
		s, err := st.Metadata()
		if err != nil {
			return "", err
		}
		apply(s)
		s.SessionID = config.NewSessionID()
		if storeKind != "" {
			s.CredentialStore = storeKind
		}
		if err := st.SaveSession(s); err != nil {
			return "", err
		}
		return s.CredentialStore, nil
	}
	stored, err := save(storeKind)
	if err == nil {
		return stored, nil
	}
	if !errors.Is(err, config.ErrKeyringUnavailable) {
		return "", app.ConfigError(err)
	}
	if !a.Interactive() {
		return "", keychainUnavailable(cmd, args, err)
	}
	a.Warn("The system keychain is not available.")
	if err := a.Confirm(ctx, "Store the sign-in in a file readable only by you instead?", false, ""); err != nil {
		var e *app.Error
		if errors.As(err, &e) && e.Kind == app.KindDeclined {
			e.Message = "The sign-in was not saved."
			e.Hint = "Unlock the keychain and run " + fixCommand(cmd, args) + " again."
		}
		return "", err
	}
	stored, err = save(config.StoreFile)
	if err != nil {
		return "", app.ConfigError(err)
	}
	return stored, nil
}

// keychainUnavailable is the error for a sign-in that cannot be saved in
// the keychain, with the command that stores it in a file instead.
func keychainUnavailable(cmd *cobra.Command, args []string, err error) *app.Error {
	return &app.Error{
		Kind:    app.KindConfig,
		Message: "The system keychain is not available, so the sign-in was not saved.",
		Hint:    "Unlock the keychain and try again, or store the sign-in in a file readable only by you: FIC_NO_KEYRING=1 " + fixCommand(cmd, args),
		Err:     err,
	}
}

// finishLogin chooses the company (login only) and prints the result.
func finishLogin(ctx context.Context, a *app.App, token string, user *auth.User, scopes []string, store string, chooseCompany bool) error {
	st, err := a.Store()
	if err != nil {
		return err
	}
	who := user.Email
	if user.Name != "" && user.Email != "" {
		who = user.Name + " (" + user.Email + ")"
	} else if user.Name != "" {
		who = user.Name
	}
	if who == "" {
		a.Success("Signed in.")
	} else {
		a.Success("Signed in as %s.", who)
	}
	switch {
	case scopes == nil:
		a.Info("Permissions: those of the token (checked by Fatture in Cloud).")
	case !chooseCompany:
		a.Info("Permissions: %s", strings.Join(scopes, " "))
	case isReadOnly(scopes):
		a.Info("Permissions: read-only. Add more when needed with: fic auth grant SCOPE")
	default:
		a.Info("Permissions: %s", strings.Join(scopes, " "))
	}
	if store == config.StoreFile {
		a.Info("Stored in %s (readable only by you).", st.Paths().AuthFile())
	} else {
		a.Info("Stored in the system keychain.")
	}

	var companies []auth.Company
	if chooseCompany {
		companies = chooseCompanyAfterLogin(ctx, a, st, token)
	}
	companyID, _ := st.CompanyID()
	if a.JSON {
		out := map[string]any{
			"user_name":        nullable(user.Name),
			"user_email":       nullable(user.Email),
			"scopes":           scopes,
			"company_id":       nil,
			"credential_store": store,
			"companies":        companyList(companies),
		}
		if scopes == nil {
			out["scopes"] = nil
		}
		if companyID > 0 {
			out["company_id"] = companyID
		}
		return a.PrintJSON(out)
	}
	return nil
}

func isReadOnly(scopes []string) bool {
	for _, s := range scopes {
		if strings.HasSuffix(s, ":a") {
			return false
		}
	}
	return true
}

// chooseCompanyAfterLogin sets the default company: the only one, the one
// the person picks, or (non-interactive, several) none with a hint. It never
// fails the login.
func chooseCompanyAfterLogin(ctx context.Context, a *app.App, st *config.Store, token string) []auth.Company {
	companies, err := auth.FetchCompanies(ctx, auth.NewClientWith(a, auth.PlainToken(token)))
	if err != nil {
		a.Warn("Could not read your companies: %s", app.AsError(err).Message)
		a.Hint("Choose the default company later with: fic company set")
		return nil
	}
	set := func(c auth.Company) {
		if err := st.SetConfig("company_id", c.ID); err != nil {
			a.Warn("Could not save the default company: %s", app.ConfigError(err).Message)
			return
		}
		a.Success("Default company: %s (ID %d).", c.Name, c.ID)
	}
	switch len(companies) {
	case 0:
		a.Warn("This account has no companies.")
		return companies
	case 1:
		set(companies[0])
		return companies
	}
	current, _ := st.CompanyID()
	for _, c := range companies {
		if c.ID == current {
			a.Info("Default company: %s (ID %d). Change it with: fic company set", c.Name, c.ID)
			return companies
		}
	}
	if a.Interactive() {
		c, err := promptCompany(ctx, a, companies, current)
		if err == nil {
			set(c)
			return companies
		}
		a.Warn("No default company chosen.")
	} else if !a.JSON {
		a.Info("This account has several companies:")
		printCompanies(a, companies)
	}
	a.Hint("Choose the default one with: fic company set COMPANY_ID")
	return companies
}

// readSecret reads one secret from stdin: a line on a terminal (after a
// prompt on stderr), everything otherwise. When prompts are off (--no-input,
// FIC_NO_INPUT, CI, --json) a terminal is not read: it fails with exit 2 and
// redirect, the command to run with the secret on stdin.
func readSecret(a *app.App, prompt, redirect string) (string, error) {
	if a.InTTY {
		if !a.Interactive() {
			return "", app.InputRequired("Pass it on stdin: "+redirect, "Prompts are off (--no-input, FIC_NO_INPUT, CI or --json), so the secret cannot be typed at the terminal.")
		}
		fmt.Fprint(a.Err, prompt)
		if f, ok := a.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
			// Do not echo the secret on screen.
			b, err := term.ReadPassword(int(f.Fd()))
			fmt.Fprintln(a.Err)
			if err != nil {
				return "", app.UsageError("Pass it on stdin: "+redirect, "Could not read the secret: %v", err)
			}
			return strings.TrimSpace(string(b)), nil
		}
		line, err := bufio.NewReader(a.In).ReadString('\n')
		if err != nil && line == "" {
			return "", app.UsageError("Pass it on stdin: "+redirect, "Nothing was read from stdin.")
		}
		return strings.TrimSpace(line), nil
	}
	data, err := io.ReadAll(io.LimitReader(a.In, 64<<10))
	if err != nil {
		return "", app.UsageError("Pass it on stdin: "+redirect, "Could not read stdin: %v", err)
	}
	return strings.TrimSpace(string(data)), nil
}

func expiresAt(a *app.App, expiresIn int64) int64 {
	if expiresIn <= 0 {
		return 0
	}
	return a.Now().Unix() + expiresIn
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func humanSeconds(s int64) string {
	switch {
	case s >= 120 && s%60 == 0:
		return fmt.Sprintf("%d minutes", s/60)
	case s >= 120:
		return fmt.Sprintf("%d minutes", (s+30)/60)
	default:
		return fmt.Sprintf("%d seconds", s)
	}
}

// writeJSONLine writes one compact JSON object and a newline.
func writeJSONLine(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
