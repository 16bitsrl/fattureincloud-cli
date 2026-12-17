package auth

import (
	"strconv"
	"strings"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

// LocalContext is the sign-in and the company the next command would use,
// from local data only: FIC_TOKEN and FIC_COMPANY_ID win over what is stored.
type LocalContext struct {
	// TokenFrom is "FIC_TOKEN", "keyring" or "file"; "" when not signed in.
	TokenFrom string
	// Session is the stored sign-in. With FIC_TOKEN it is empty: nothing is
	// known about that token's user, permissions or expiry.
	Session *config.Session
	// CompanyID is the default company (0 when none), CompanyFrom "env",
	// "config" or "".
	CompanyID   int64
	CompanyFrom string
}

// ResolveLocal returns the local context. withTokens reads the stored tokens
// too (the system keychain); otherwise only auth.json is read. With
// FIC_TOKEN the stored sign-in is not read at all. The context is returned
// also with an error, filled as far as it got.
func ResolveLocal(a *app.App, st *config.Store, withTokens bool) (*LocalContext, error) {
	c := &LocalContext{Session: &config.Session{}}
	if a.Env("FIC_TOKEN") != "" {
		c.TokenFrom = "FIC_TOKEN"
	} else {
		sess, err := st.Metadata()
		if withTokens && err == nil {
			sess, err = st.Session()
		}
		if err != nil {
			return c, app.ConfigError(err)
		}
		c.Session = sess
		if (withTokens && sess.SignedIn()) || (!withTokens && sess.HasSignIn()) {
			c.TokenFrom = sess.CredentialStore
		}
	}
	var err error
	c.CompanyID, c.CompanyFrom, err = EffectiveCompany(a, st)
	return c, err
}

// EffectiveCompany returns the default company and where it comes from
// ("env", "config", or "" when none is set).
func EffectiveCompany(a *app.App, st *config.Store) (int64, string, error) {
	n, err := envCompany(a)
	if err != nil {
		return 0, "", err
	}
	if n > 0 {
		return n, "env", nil
	}
	id, err := st.CompanyID()
	if err != nil {
		return 0, "", app.ConfigError(err)
	}
	if id > 0 {
		return id, "config", nil
	}
	return 0, "", nil
}

// envCompany returns the company in FIC_COMPANY_ID (0 when unset), read the
// same way by every command.
func envCompany(a *app.App) (int64, error) {
	v := a.Env("FIC_COMPANY_ID")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n <= 0 {
		return 0, app.UsageError("Set FIC_COMPANY_ID to a company id, or unset it.", "FIC_COMPANY_ID is not a valid company id: %q", v)
	}
	return n, nil
}
