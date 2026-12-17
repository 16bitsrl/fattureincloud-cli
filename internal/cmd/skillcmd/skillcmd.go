// Package skillcmd implements `fic skill`: print the agent skill shipped
// with the binary, install it where agents look for skills, and keep the
// installed copies current.
package skillcmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	fic "github.com/16bitsrl/fattureincloud-cli"
	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

// SkillName is the folder the skill is installed into.
const SkillName = "fattureincloud"

const embedRoot = "skills/" + SkillName

// StateFile records the installed copies and the hash of every file written,
// so `fic skill update` only touches files nobody edited.
const StateFile = "skills.json"

// Targets maps --target to the skills folder, relative to the home folder
// (or to the project with --project):
//
//	claude  ~/.claude/skills   (Claude Code)
//	codex   ~/.agents/skills   (OpenAI Codex)
//	gemini  ~/.gemini/skills   (Gemini CLI; it also reads ~/.agents/skills)
//	agents  ~/.agents/skills   (the shared folder read by Codex, Gemini CLI and others)
var Targets = map[string]string{
	"claude": ".claude/skills",
	"codex":  ".agents/skills",
	"gemini": ".gemini/skills",
	"agents": ".agents/skills",
}

var targetOrder = []string{"claude", "codex", "gemini", "agents"}

// allTargets are the distinct folders --all installs into: Claude Code's,
// and the shared .agents one that Codex and Gemini CLI read.
var allTargets = []string{"claude", "agents"}

// Register adds the commands of this package to root.
func Register(root *cobra.Command, a *app.App) {
	var list bool
	cmd := &cobra.Command{
		Use:   "skill [TOPIC]",
		Short: "Print the agent guide, or install it for Claude Code, Codex and Gemini",
		Long: `Print the guide for AI agents shipped with this fic (SKILL.md), or one of its
reference topics. The guide always matches the installed version.

Use fic skill install to put it where your agent looks for skills.`,
		Example: `  fic skill
  fic skill --list
  fic skill api-basics
  fic skill install
  fic skill install --all`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			topics, err := Topics()
			if err != nil {
				return err
			}
			if list {
				if a.JSON {
					return a.PrintJSON(topics)
				}
				for _, t := range topics {
					a.Println(t)
				}
				return nil
			}
			file := "SKILL.md"
			if len(args) == 1 {
				topic := strings.TrimSuffix(args[0], ".md")
				if !contains(topics, topic) {
					return app.UsageError("Topics: "+strings.Join(topics, ", "), "Unknown topic %q.", args[0])
				}
				file = "references/" + topic + ".md"
			}
			data, err := fs.ReadFile(fic.Skills, embedRoot+"/"+file)
			if err != nil {
				return err
			}
			if a.JSON {
				return a.PrintJSON(map[string]string{"file": file, "content": string(data)})
			}
			_, err = a.Out.Write(data)
			return err
		},
	}
	cmd.Flags().BoolVar(&list, "list", false, "List the reference topics")
	cmd.AddCommand(installCmd(a), updateCmd(a))
	root.AddCommand(cmd)
}

// Topics lists the reference pages, sorted.
func Topics() ([]string, error) {
	entries, err := fs.ReadDir(fic.Skills, embedRoot+"/references")
	if err != nil {
		return nil, err
	}
	var topics []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".md") {
			topics = append(topics, strings.TrimSuffix(e.Name(), ".md"))
		}
	}
	sort.Strings(topics)
	return topics, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// --- install ----------------------------------------------------------------

type installed struct {
	Target string `json:"target,omitempty"`
	Path   string `json:"path"`
}

func installCmd(a *app.App) *cobra.Command {
	var targets []string
	var all, project, print bool
	var dir string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install the agent skill (default: for Claude Code)",
		Long: `Copy the skill into the folder your agent reads skills from:

  claude   ~/.claude/skills/fattureincloud   Claude Code (the default)
  codex    ~/.agents/skills/fattureincloud   OpenAI Codex
  gemini   ~/.gemini/skills/fattureincloud   Gemini CLI
  agents   ~/.agents/skills/fattureincloud   shared folder read by Codex, Gemini CLI and others

--all installs for Claude Code and in the shared .agents folder. --project
installs in the current repository instead of your home folder, --dir in any
skills folder. Running it again replaces the files with this version's.

fic upgrade refreshes the installed copies; files you edited are left alone.`,
		Example: `  fic skill install
  fic skill install --target codex
  fic skill install --all
  fic skill install --target claude --project
  fic skill install --dir ./my-skills
  fic skill install --all --print`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			for _, t := range targets {
				if _, ok := Targets[t]; !ok {
					return app.UsageError("Valid targets: claude|codex|gemini|agents", "Unknown target %q.", t)
				}
			}
			if all {
				targets = append(targets, allTargets...)
			}
			if len(targets) == 0 && dir == "" {
				targets = []string{"claude"}
			}
			base, err := baseDir(a, project)
			if err != nil {
				return err
			}
			var dests []installed
			seen := map[string]bool{}
			add := func(target, p string) {
				if !seen[p] {
					seen[p] = true
					dests = append(dests, installed{Target: target, Path: p})
				}
			}
			for _, t := range targetOrder {
				if contains(targets, t) {
					add(t, filepath.Join(base, filepath.FromSlash(Targets[t]), SkillName))
				}
			}
			if dir != "" {
				abs, err := filepath.Abs(dir)
				if err != nil {
					return app.UsageError("", "Invalid --dir: %v", err)
				}
				add("", filepath.Join(abs, SkillName))
			}

			if print {
				if a.JSON {
					return a.PrintJSON(map[string]any{"would_install": dests})
				}
				for _, d := range dests {
					a.Println(d.Path)
				}
				return nil
			}
			st := loadState(a)
			for _, d := range dests {
				if err := install(st, d.Path); err != nil {
					return app.Errorf(app.KindFailed, "Check that you can write there, or choose another folder with --dir.", "Could not install the skill in %s: %v", d.Path, err)
				}
			}
			if err := saveState(a, st); err != nil {
				a.Warn("Could not record the installed skill (fic upgrade will not refresh it): %v", err)
			}
			if a.JSON {
				return a.PrintJSON(map[string]any{"installed": dests, "version": a.Version})
			}
			for _, d := range dests {
				a.Println(d.Path)
			}
			a.Success("Skill installed. Your agent picks it up in its next session.")
			return nil
		},
	}
	f := cmd.Flags()
	f.StringSliceVar(&targets, "target", nil, "Agent to install for: claude|codex|gemini|agents (repeatable)")
	f.BoolVar(&all, "all", false, "Install for Claude Code and in the shared .agents folder (Codex, Gemini CLI)")
	f.BoolVar(&project, "project", false, "Install in the current repository instead of your home folder")
	f.StringVar(&dir, "dir", "", "Install into this skills `folder` (creates <folder>/fattureincloud)")
	f.BoolVar(&print, "print", false, "Print the folders it would write, write nothing")
	return cmd
}

// baseDir is the home folder, or the root of the current repository.
func baseDir(a *app.App, project bool) (string, error) {
	if project {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		for d := wd; ; {
			if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
				return d, nil
			}
			parent := filepath.Dir(d)
			if parent == d {
				return wd, nil
			}
			d = parent
		}
	}
	for _, k := range []string{"HOME", "USERPROFILE"} {
		if v := a.Env(k); v != "" {
			return v, nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", app.Errorf(app.KindFailed, "Use --dir to choose the folder.", "Cannot find your home folder: %v", err)
	}
	return home, nil
}

// skillFiles returns the embedded files by slash path relative to the skill.
func skillFiles() (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(fic.Skills, embedRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fic.Skills, p)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(p, embedRoot+"/")] = data
		return nil
	})
	return files, err
}

func hash(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// install writes every file and records its hash. Files written by an
// earlier version that this one no longer ships are removed if unedited.
func install(st *state, dir string) error {
	files, err := skillFiles()
	if err != nil {
		return err
	}
	prev := st.Installs[dir]
	rec := record{Files: map[string]string{}}
	for rel, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := config.WriteFileAtomic(p, data, 0o644); err != nil {
			return err
		}
		rec.Files[rel] = hash(data)
	}
	for rel, h := range prev.Files {
		if _, still := files[rel]; !still {
			removeIfUnedited(filepath.Join(dir, filepath.FromSlash(rel)), h)
		}
	}
	st.Installs[dir] = rec
	return nil
}

func removeIfUnedited(p, recorded string) {
	if data, err := os.ReadFile(p); err == nil && hash(data) == recorded {
		_ = os.Remove(p)
	}
}

// --- update -----------------------------------------------------------------

type updateResult struct {
	Path    string   `json:"path"`
	Updated []string `json:"updated"`
	Kept    []string `json:"kept_edited"`
}

func updateCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "update",
		Short: "Refresh installed copies of the skill to this version",
		Long: `Rewrite the skill files installed with fic skill install so they match this
version of fic. Files you edited (or deleted) are left alone. fic upgrade
runs this for you.`,
		Example: "  fic skill update\n  fic skill update --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st := loadState(a)
			results, err := refresh(st)
			if err != nil {
				return err
			}
			if err := saveState(a, st); err != nil {
				return app.Errorf(app.KindFailed, "", "Could not record the installed skill: %v", err)
			}
			if a.JSON {
				return a.PrintJSON(map[string]any{"skills": results})
			}
			if len(results) == 0 {
				a.Info("No installed skill to update. Install it with: fic skill install")
				return nil
			}
			for _, r := range results {
				a.Println(r.Path)
				if len(r.Kept) > 0 {
					a.Warn("Left as you edited them: %s", strings.Join(r.Kept, ", "))
				}
			}
			a.Success("Skill updated to fic %s.", a.Version)
			return nil
		},
	}
}

// refresh updates every recorded install where files still match the hash
// fic wrote. Installs whose folder is gone are forgotten.
func refresh(st *state) ([]updateResult, error) {
	files, err := skillFiles()
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(st.Installs))
	for d := range st.Installs {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	results := []updateResult{}
	for _, dir := range dirs {
		rec := st.Installs[dir]
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			delete(st.Installs, dir)
			continue
		}
		res := updateResult{Path: dir, Updated: []string{}, Kept: []string{}}
		next := record{Files: map[string]string{}}
		names := make([]string, 0, len(files))
		for rel := range files {
			names = append(names, rel)
		}
		sort.Strings(names)
		for _, rel := range names {
			data := files[rel]
			p := filepath.Join(dir, filepath.FromSlash(rel))
			recorded, known := rec.Files[rel]
			cur, readErr := os.ReadFile(p)
			switch {
			case known && readErr != nil:
				// Deleted by the person: leave it deleted.
				res.Kept = append(res.Kept, rel)
				continue
			case known && hash(cur) != recorded:
				res.Kept = append(res.Kept, rel)
				next.Files[rel] = recorded
				continue
			case !known && readErr == nil && hash(cur) != hash(data):
				// A file fic never wrote is in the way.
				res.Kept = append(res.Kept, rel)
				continue
			}
			if readErr == nil && hash(cur) == hash(data) {
				next.Files[rel] = hash(data)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return nil, err
			}
			if err := config.WriteFileAtomic(p, data, 0o644); err != nil {
				return nil, err
			}
			next.Files[rel] = hash(data)
			res.Updated = append(res.Updated, rel)
		}
		for rel, h := range rec.Files {
			if _, still := files[rel]; !still {
				removeIfUnedited(filepath.Join(dir, filepath.FromSlash(rel)), h)
			}
		}
		st.Installs[dir] = next
		results = append(results, res)
	}
	return results, nil
}

// --- state ------------------------------------------------------------------

type record struct {
	Files map[string]string `json:"files"`
}

type state struct {
	Installs map[string]record `json:"installs"`
}

func statePath(a *app.App) string { return a.Paths().StateFile(StateFile) }

func loadState(a *app.App) *state {
	st := &state{Installs: map[string]record{}}
	if data, err := os.ReadFile(statePath(a)); err == nil {
		_ = json.Unmarshal(data, st)
	}
	if st.Installs == nil {
		st.Installs = map[string]record{}
	}
	return st
}

func saveState(a *app.App, st *state) error {
	p := statePath(a)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(p, append(data, '\n'), 0o600)
}
