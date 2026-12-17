package app_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

func TestASignInChangedWhileSavingSaysWhatToDo(t *testing.T) {
	e := app.ConfigError(fmt.Errorf("move: %w", config.ErrSignInChanged))
	if e.ExitCode() != 3 || e.Hint == "" || strings.Contains(e.Message, "being saved") {
		t.Fatalf("got %+v", e)
	}
	if !errors.Is(e, config.ErrSignInChanged) {
		t.Fatal("the cause is lost")
	}
	if app.SignInChanged() == app.SignInChanged() {
		t.Fatal("the error is shared between requests")
	}
}
