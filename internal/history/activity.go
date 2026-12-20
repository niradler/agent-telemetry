package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Classify the leading program only. Do not retain command strings, flags,
// filenames, environment expansions, or arbitrary words from shell scripts.
var (
	programs  = strings.Fields("git gh go gofmt bun node npm pnpm npx yarn python python3 py uv pip cargo rustc gcc rg grep fd find cat ls dir pwd cd echo cp mv mkdir curl wget jq sed awk head tail wc sort bash sh zsh pwsh powershell cmd docker kubectl helm ssh scp spec claude codex opencode dotnet java make cmake pytest ruff tsc git-lfs get-content get-childitem get-item get-command get-location get-process get-date set-location select-string test-path invoke-restmethod invoke-webrequest start-sleep start-job")
	skillName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,79}$")
)

func program(value string) string {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return "other"
	}
	name := strings.ToLower(filepath.Base(strings.ReplaceAll(strings.Trim(fields[0], "'\""), "\\", "/")))
	name = strings.TrimSuffix(name, ".exe")
	if slices.Contains(programs, name) {
		return name
	}
	return "other"
}

func folder(value string) string {
	clean := strings.TrimRight(strings.ReplaceAll(value, "\\", "/"), "/")
	if clean == "" {
		return ""
	}
	parts := strings.Split(clean, "/")
	name := parts[len(parts)-1]
	if len(parts) > 1 && (strings.EqualFold(parts[len(parts)-2], "users") || strings.EqualFold(parts[len(parts)-2], "home")) || strings.HasSuffix(name, ":") {
		return "home"
	}
	return safeLabel(name)
}

func (s *Scan) command(r Event, shell, command string) {
	o := s.observe(r, "command", program(command))
	o.Method = safeLabel(shell)
}

func (s *Scan) commandEvent(r Event, item json.RawMessage) {
	var v struct {
		Type, Status string
		Command      []string
		Duration     struct{ Secs, Nanos int64 }
	}
	if json.Unmarshal(item, &v) != nil || v.Type != "CommandExecution" || len(v.Command) == 0 {
		return
	}
	shell := program(filepath.Base(strings.ReplaceAll(v.Command[0], "\\", "/")))
	command := v.Command[0]
	if len(v.Command) > 1 && (shell == "pwsh" || shell == "powershell" || shell == "bash" || shell == "sh" || shell == "cmd" || shell == "zsh") {
		command = v.Command[len(v.Command)-1]
	}
	s.command(r, shell, command)
	o := &s.details[len(s.details)-1]
	switch v.Status {
	case "completed", "failed", "declined":
		o.Status = v.Status
	}
	o.Duration = max(int64(0), v.Duration.Secs*1000+v.Duration.Nanos/1000000)
}

// Only inspect known installed skill roots. Transcript-provided paths are
// untrusted. No file contents are copied into the observations.
func (s *Scan) skillSizes(home string) {
	sizes := map[string]int64{}
	for _, pattern := range []string{".agents/skills/*/SKILL.md", ".claude/skills/*/SKILL.md", ".codex/skills/*/SKILL.md", ".codex/plugins/cache/*/*/*/skills/*/SKILL.md"} {
		matches, _ := filepath.Glob(filepath.Join(home, pattern))
		for _, file := range matches {
			label := filepath.Base(filepath.Dir(file))
			if !skillName.MatchString(label) {
				continue
			}
			info, e := os.Lstat(file)
			if e != nil || !info.Mode().IsRegular() {
				continue
			}
			size := info.Size()
			if old, ok := sizes[label]; ok && old != size {
				size = 0
			}
			sizes[label] = size
		}
	}
	for i := range s.details {
		o := &s.details[i]
		if o.Kind == "skill" || o.Kind == "skill_file" {
			o.SkillBytes = sizes[o.Label]
		}
	}
}
