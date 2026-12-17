package skillcmd_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
)

func TestSkillPrintsTheGuideAndTopics(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("skill")
	if r.Code != 0 || !strings.HasPrefix(r.Stdout, "---\nname: fattureincloud") {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("skill", "--list")
	if r.Code != 0 || !strings.Contains(r.Stdout, "api-basics\n") || !strings.Contains(r.Stdout, "xml-import\n") {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("skill", "api-basics")
	if r.Code != 0 || len(r.Stdout) < 100 {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("skill", "nope")
	if r.Code != 2 || !strings.Contains(r.Stderr, "api-basics") {
		t.Fatalf("unknown topic: %+v", r)
	}
}

func TestInstallForEveryAgent(t *testing.T) {
	e := clitest.New(t)
	home := e.Vars["HOME"]
	r := e.Run("skill", "install", "--all", "--target", "gemini", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	var out struct {
		Installed []struct{ Target, Path string }
	}
	json.Unmarshal([]byte(r.Stdout), &out)
	want := []string{".claude/skills/fattureincloud", ".gemini/skills/fattureincloud", ".agents/skills/fattureincloud"}
	if len(out.Installed) != len(want) {
		t.Fatalf("installed %+v", out.Installed)
	}
	for _, w := range want {
		if _, err := os.Stat(filepath.Join(home, w, "SKILL.md")); err != nil {
			t.Errorf("missing %s: %v", w, err)
		}
		if _, err := os.Stat(filepath.Join(home, w, "references", "api-basics.md")); err != nil {
			t.Errorf("missing references in %s", w)
		}
	}
}

func TestLegacyInstallSkillInstallsForClaude(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("install-skill")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if _, err := os.Stat(filepath.Join(e.Vars["HOME"], ".claude/skills/fattureincloud/SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestPrintWritesNothing(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("skill", "install", "--target", "codex", "--print")
	want := filepath.Join(e.Vars["HOME"], ".agents/skills/fattureincloud") + "\n"
	if r.Code != 0 || r.Stdout != want {
		t.Fatalf("got %+v", r)
	}
	if _, err := os.Stat(filepath.Join(e.Vars["HOME"], ".agents")); !os.IsNotExist(err) {
		t.Fatal("--print wrote files")
	}
}

func TestUnknownTargetIsUsage(t *testing.T) {
	e := clitest.New(t)
	if r := e.Run("skill", "install", "--target", "cursor"); r.Code != 2 || !strings.Contains(r.Stderr, "claude|codex|gemini|agents") {
		t.Fatalf("got %+v", r)
	}
}

func TestUpdateRefreshesOnlyUneditedFiles(t *testing.T) {
	e := clitest.New(t)
	dir := filepath.Join(t.TempDir(), "skills")
	if r := e.Run("skill", "install", "--dir", dir); r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	skill := filepath.Join(dir, "fattureincloud", "SKILL.md")
	ref := filepath.Join(dir, "fattureincloud", "references", "api-basics.md")
	gone := filepath.Join(dir, "fattureincloud", "references", "workflows.md")

	// Simulate an older version: rewrite the state as if fic had written
	// "old" content, and put that content on disk for SKILL.md.
	stateFile := filepath.Join(e.Vars["FIC_STATE_DIR"], "skills.json")
	var st struct {
		Installs map[string]struct {
			Files map[string]string `json:"files"`
		} `json:"installs"`
	}
	data, _ := os.ReadFile(stateFile)
	json.Unmarshal(data, &st)
	rec := st.Installs[filepath.Join(dir, "fattureincloud")]
	os.WriteFile(skill, []byte("old"), 0o644)
	rec.Files["SKILL.md"] = sha("old")
	// The person edited a reference and deleted another.
	os.WriteFile(ref, []byte("my notes"), 0o644)
	os.Remove(gone)
	st.Installs[filepath.Join(dir, "fattureincloud")] = rec
	data, _ = json.Marshal(st)
	os.WriteFile(stateFile, data, 0o600)

	r := e.Run("skill", "update", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	got, _ := os.ReadFile(skill)
	if !strings.HasPrefix(string(got), "---\nname: fattureincloud") {
		t.Fatalf("unedited SKILL.md not refreshed: %q", got)
	}
	if got, _ := os.ReadFile(ref); string(got) != "my notes" {
		t.Fatalf("edited file overwritten: %q", got)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatal("deleted file recreated")
	}
	if !strings.Contains(r.Stdout, `"SKILL.md"`) || !strings.Contains(r.Stdout, "references/api-basics.md") {
		t.Fatalf("report %s", r.Stdout)
	}

	// Edits survive later updates too.
	e.Run("skill", "update")
	if got, _ := os.ReadFile(ref); string(got) != "my notes" {
		t.Fatal("edited file overwritten on second update")
	}
}

func TestUpdateWithNothingInstalled(t *testing.T) {
	e := clitest.New(t)
	r := e.Run("skill", "update")
	if r.Code != 0 || !strings.Contains(r.Stderr, "fic skill install") {
		t.Fatalf("got %+v", r)
	}
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
