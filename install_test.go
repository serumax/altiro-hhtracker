package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCodexInstallPreservesHooksAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "hooks.json")
	raw := []byte(`{"description":"existing","future":{"number":1234567890123456789},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"other-stop"}]}],"UserPromptSubmit":[{"custom":"keep","hooks":[{"type":"command","command":"other"}]}]}}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	run := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return nil, nil
	}
	executable := filepath.Join(t.TempDir(), "tracker's binary")
	if err := installCodex(home, executable, run); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := installCodex(home, executable, run); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(path)
	if string(first) != string(second) {
		t.Fatal("reinstall duplicated or reformatted hooks")
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(first, &document); err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	json.Compact(&compact, document["future"])
	if compact.String() != `{"number":1234567890123456789}` {
		t.Fatalf("unknown precision/field changed: %s", document["future"])
	}
	var hooks map[string]json.RawMessage
	json.Unmarshal(document["hooks"], &hooks)
	if !strings.Contains(string(hooks["Stop"]), "other-stop") || strings.Contains(string(hooks["Stop"]), "hh-tracker") {
		t.Fatalf("Stop changed: %s", hooks["Stop"])
	}
	var groups []struct {
		Custom string           `json:"custom"`
		Hooks  []map[string]any `json:"hooks"`
	}
	json.Unmarshal(hooks["UserPromptSubmit"], &groups)
	if len(groups) != 2 || groups[0].Custom != "keep" || groups[0].Hooks[0]["command"] != "other" {
		t.Fatalf("existing group changed: %+v", groups)
	}
	expected := []string{"codex", "mcp", "add", "altiro-hhtracker", "--", executable}
	if len(calls) != 2 || !reflect.DeepEqual(calls[0], expected) || !reflect.DeepEqual(calls[1], expected) {
		t.Fatalf("unsafe CLI arguments: %v", calls)
	}
	mode, _ := os.Stat(path)
	if mode.Mode().Perm() != 0600 {
		t.Fatalf("permissions changed: %v", mode.Mode())
	}
}

func TestCodexMalformedHooksRefusedBeforeRegistration(t *testing.T) {
	for _, raw := range []string{``, `{broken`, `null`, `[]`, `{"hooks":null}`, `{"hooks":{"UserPromptSubmit":{}}}`, `{"hooks":{"UserPromptSubmit":[{"hooks":null}]}}`, `{"hooks":{},"hooks":{}}`, `{"hooks":{"UserPromptSubmit":[{"hooks":[{}]}]}}`, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":7}]}]}}`, `{} {}`} {
		t.Run(raw, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "hooks.json")
			os.WriteFile(path, []byte(raw), 0600)
			called := false
			err := installCodex(home, "/tmp/tracker", func(string, ...string) ([]byte, error) { called = true; return nil, nil })
			if err == nil || called {
				t.Fatalf("malformed config registered or accepted: %v called=%v", err, called)
			}
			after, _ := os.ReadFile(path)
			if string(after) != raw {
				t.Fatal("malformed file overwritten")
			}
		})
	}
}

func TestCodexRegistrationFailureDoesNotWriteHooks(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "hooks.json")
	raw := []byte(`{"hooks":{}}`)
	os.WriteFile(path, raw, 0600)
	err := installCodex(home, "/tmp/tracker", func(string, ...string) ([]byte, error) { return []byte("failure"), errors.New("failed") })
	if err == nil {
		t.Fatal("failure reported as success")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(raw) {
		t.Fatal("hooks changed after CLI failure")
	}
}

func TestCodexOwnedHandlerUpdatePreservesUnknownFields(t *testing.T) {
	raw := []byte(`{"hooks":{"UserPromptSubmit":[{"matcher":"ignored","future":"keep","hooks":[{"type":"command","command":"old","statusMessage":"HH Tracker: project context","future":1234567890123456789},{"type":"command","command":"unrelated"}]}]}}`)
	output, err := mergeCodexHooks(raw, "/new/tracker")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "1234567890123456789") || !strings.Contains(string(output), "unrelated") || !strings.Contains(string(output), "ignored") || strings.Contains(string(output), `"command": "old"`) {
		t.Fatalf("owned merge lost unrelated fields: %s", output)
	}
	again, err := mergeCodexHooks(output, "/new/tracker")
	if err != nil || !bytes.Equal(output, again) {
		t.Fatalf("merge not idempotent: %v", err)
	}
}

func TestCodexConcurrentConfigChangeReportsPartial(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "hooks.json")
	os.WriteFile(path, []byte(`{"hooks":{}}`), 0600)
	changed := []byte(`{"description":"changed by human","hooks":{}}`)
	err := installCodex(home, "/tracker", func(string, ...string) ([]byte, error) { os.WriteFile(path, changed, 0600); return nil, nil })
	if err == nil || !strings.Contains(err.Error(), "MCP registered, hooks not installed") {
		t.Fatalf("missing partial outcome: %v", err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(changed, after) {
		t.Fatal("concurrent change overwritten")
	}
}

func TestInstallRefusesSymlinkAndPreservesOpenCode(t *testing.T) {
	home := t.TempDir()
	actual := filepath.Join(home, "actual.json")
	os.WriteFile(actual, []byte(`{"hooks":{}}`), 0600)
	if err := os.Symlink(actual, filepath.Join(home, "hooks.json")); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := installCodex(home, "/tracker", func(string, ...string) ([]byte, error) { called = true; return nil, nil }); err == nil || called {
		t.Fatal("symlink configuration mutated")
	}
	for _, raw := range []string{`null`, `[]`, `{"mcp":null}`, `{"mcp":[]}`, `{"mcp":{},"mcp":{}}`} {
		path := filepath.Join(t.TempDir(), "config.json")
		os.WriteFile(path, []byte(raw), 0600)
		if err := installOpenCode(path); err == nil {
			t.Fatalf("malformed OpenCode config accepted: %s", raw)
		}
		after, _ := os.ReadFile(path)
		if string(after) != raw {
			t.Fatal("malformed OpenCode config overwritten")
		}
	}
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{"future":1234567890123456789,"mcp":{"other":{"type":"local","command":"other"}}}`)
	os.WriteFile(path, raw, 0600)
	if err := installOpenCode(path); err != nil {
		t.Fatal(err)
	}
	output, _ := os.ReadFile(path)
	if !strings.Contains(string(output), "1234567890123456789") || !strings.Contains(string(output), `"other"`) {
		t.Fatalf("OpenCode fields lost: %s", output)
	}
	first := append([]byte{}, output...)
	installOpenCode(path)
	output, _ = os.ReadFile(path)
	if !bytes.Equal(first, output) {
		t.Fatal("OpenCode reinstall not idempotent")
	}
}

func TestInstallClientsReportsPartialAndKeepsLegacyMCP(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{}`), 0600)
	codeDir := filepath.Join(home, ".config", "opencode")
	os.MkdirAll(codeDir, 0700)
	os.WriteFile(filepath.Join(codeDir, "config.json"), []byte(`{"mcp":{"other":{"command":"other"}}}`), 0600)
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(codexHome, 0700)
	os.WriteFile(filepath.Join(codexHome, "hooks.json"), []byte(`{broken`), 0600)
	var calls [][]string
	run := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return nil, nil
	}
	var output bytes.Buffer
	err := installClients(home, codexHome, "/tracker", func(string) (string, error) { return "/codex", nil }, run, &output)
	if err == nil || !strings.Contains(err.Error(), "2 clients configured, 1 failed") || !strings.Contains(output.String(), "refused before MCP") {
		t.Fatalf("partial install misleading: %v %s", err, output.String())
	}
	expected := [][]string{{"claude", "mcp", "remove", "altiro-hhtracker", "--scope", "user"}, {"claude", "mcp", "add", "altiro-hhtracker", "--scope", "user", "--", "altiro-hhtracker"}}
	if !reflect.DeepEqual(calls, expected) {
		t.Fatalf("legacy command changed or Codex mutated: %v", calls)
	}
}

func TestCodexReinstallDetectsConcurrentRemoval(t *testing.T) {
	home := t.TempDir()
	noop := func(string, ...string) ([]byte, error) { return nil, nil }
	if err := installCodex(home, "/tracker", noop); err != nil {
		t.Fatal(err)
	}
	changed := []byte(`{"hooks":{}}`)
	err := installCodex(home, "/tracker", func(string, ...string) ([]byte, error) {
		os.WriteFile(filepath.Join(home, "hooks.json"), changed, 0600)
		return nil, nil
	})
	if err == nil {
		t.Fatal("reported hook installed after concurrent removal")
	}
	after, _ := os.ReadFile(filepath.Join(home, "hooks.json"))
	if !bytes.Equal(after, changed) {
		t.Fatal("concurrent removal overwritten")
	}
}

func claudeHookPath(home string) string { return filepath.Join(home, ".claude", "settings.json") }

func TestClaudeHookInstallCreatesSettingsWithOnlyHooks(t *testing.T) {
	home := t.TempDir()
	executable := filepath.Join(t.TempDir(), "altiro-hhtracker")
	if err := installClaudeHook(claudeHookPath(home), executable); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(claudeHookPath(home))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Hooks map[string][]struct {
			Hooks []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	json.Unmarshal(raw, &generic)
	if len(generic) != 1 || len(document.Hooks) != 1 {
		t.Fatalf("new settings must contain only hooks: %s", raw)
	}
	groups := document.Hooks["UserPromptSubmit"]
	if len(groups) != 1 || len(groups[0].Hooks) != 1 {
		t.Fatalf("expected one group with one handler: %s", raw)
	}
	handler := groups[0].Hooks[0]
	if handler["type"] != "command" || handler["command"] != "'"+executable+"' hook claude" || handler["timeout"] != float64(10) || len(handler) != 3 {
		t.Fatalf("unexpected handler: %v", handler)
	}
	info, _ := os.Stat(claudeHookPath(home))
	if info.Mode().Perm() != 0600 {
		t.Fatalf("new settings permissions: %v", info.Mode())
	}
}

func TestClaudeHookMergePreservesSettingsAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	path := claudeHookPath(home)
	os.MkdirAll(filepath.Dir(path), 0700)
	raw := []byte(`{"model":"opus","env":{"A":"1"},"future":1234567890123456789,"hooks":{"Stop":[{"hooks":[{"type":"command","command":"other-stop"}]}],"UserPromptSubmit":[{"matcher":"keep","hooks":[{"type":"command","command":"other-prompt","timeout":5}]}]}}`)
	os.WriteFile(path, raw, 0640)
	executable := filepath.Join(t.TempDir(), "altiro-hhtracker")
	if err := installClaudeHook(path, executable); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(path)
	if err := installClaudeHook(path, executable); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(path)
	if !bytes.Equal(first, second) {
		t.Fatalf("reinstall changed file:\n%s\n%s", first, second)
	}
	if strings.Count(string(second), "hook claude") != 1 {
		t.Fatalf("handler duplicated: %s", second)
	}
	var document map[string]json.RawMessage
	json.Unmarshal(second, &document)
	var compact bytes.Buffer
	json.Compact(&compact, document["future"])
	if compact.String() != "1234567890123456789" || !strings.Contains(string(document["env"]), `"A"`) || !strings.Contains(string(document["model"]), "opus") {
		t.Fatalf("top-level settings lost: %s", second)
	}
	var hooks map[string]json.RawMessage
	json.Unmarshal(document["hooks"], &hooks)
	if !strings.Contains(string(hooks["Stop"]), "other-stop") {
		t.Fatalf("Stop changed: %s", hooks["Stop"])
	}
	var groups []struct {
		Matcher string           `json:"matcher"`
		Hooks   []map[string]any `json:"hooks"`
	}
	json.Unmarshal(hooks["UserPromptSubmit"], &groups)
	if len(groups) != 2 || groups[0].Matcher != "keep" || groups[0].Hooks[0]["command"] != "other-prompt" || groups[0].Hooks[0]["timeout"] != float64(5) {
		t.Fatalf("existing UserPromptSubmit group changed: %+v", groups)
	}
	if len(groups[1].Hooks) != 1 || groups[1].Hooks[0]["command"] != "'"+executable+"' hook claude" {
		t.Fatalf("owned group wrong: %+v", groups[1])
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0640 {
		t.Fatalf("permissions changed: %v", info.Mode())
	}
}

func TestClaudeHookReplacesOldOwnedCopies(t *testing.T) {
	raw := []byte(`{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"'/old/altiro-hhtracker' hook claude","timeout":99,"statusMessage":"old"},{"type":"command","command":"unrelated"}]},{"hooks":[{"type":"command","command":"/older/altiro-hhtracker hook claude"}]}]}}`)
	output, err := mergeClaudeHooks(raw, "/new/altiro-hhtracker")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(output), "hook claude") != 1 || strings.Contains(string(output), "/old/") || strings.Contains(string(output), "/older/") || strings.Contains(string(output), "statusMessage") {
		t.Fatalf("old copies not replaced: %s", output)
	}
	if !strings.Contains(string(output), `"unrelated"`) || !strings.Contains(string(output), `'/new/altiro-hhtracker' hook claude`) {
		t.Fatalf("unrelated handler or new command missing: %s", output)
	}
	again, err := mergeClaudeHooks(output, "/new/altiro-hhtracker")
	if err != nil || !bytes.Equal(output, again) {
		t.Fatalf("merge not idempotent: %v", err)
	}
}

func TestClaudeHookRefusesMalformedSettingsUnchanged(t *testing.T) {
	for _, raw := range []string{``, `{broken`, `null`, `[]`, `{"hooks":null}`, `{"hooks":{"UserPromptSubmit":{}}}`, `{"hooks":{"UserPromptSubmit":null}}`, `{"hooks":{"UserPromptSubmit":[{"hooks":null}]}}`, `{"hooks":{},"hooks":{}}`, `{"hooks":{"UserPromptSubmit":[{"hooks":[{}]}]}}`, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":7}]}]}}`, `{} {}`} {
		t.Run(raw, func(t *testing.T) {
			home := t.TempDir()
			path := claudeHookPath(home)
			os.MkdirAll(filepath.Dir(path), 0700)
			os.WriteFile(path, []byte(raw), 0600)
			if err := installClaudeHook(path, filepath.Join(t.TempDir(), "altiro-hhtracker")); err == nil {
				t.Fatal("malformed settings accepted")
			}
			after, _ := os.ReadFile(path)
			if string(after) != raw {
				t.Fatal("malformed settings overwritten")
			}
		})
	}
	if _, err := mergeClaudeHooks(nil, "relative/altiro-hhtracker"); err == nil {
		t.Fatal("relative executable accepted")
	}
}

func TestClaudeHookRefusesSymlinkSettings(t *testing.T) {
	home := t.TempDir()
	actual := filepath.Join(home, "actual.json")
	os.WriteFile(actual, []byte(`{"hooks":{}}`), 0600)
	path := claudeHookPath(home)
	os.MkdirAll(filepath.Dir(path), 0700)
	if err := os.Symlink(actual, path); err != nil {
		t.Fatal(err)
	}
	if err := installClaudeHook(path, filepath.Join(t.TempDir(), "altiro-hhtracker")); err == nil {
		t.Fatal("symlink settings accepted")
	}
	after, _ := os.ReadFile(actual)
	if string(after) != `{"hooks":{}}` {
		t.Fatal("symlink target changed")
	}
}

func TestInstallClientsInstallsClaudeHookAfterMCP(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{}`), 0600)
	executable := filepath.Join(t.TempDir(), "altiro-hhtracker")
	var calls [][]string
	run := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return nil, nil
	}
	var output bytes.Buffer
	if err := installClients(home, filepath.Join(home, ".codex"), executable, func(string) (string, error) { return "", errors.New("absent") }, run, &output); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(claudeHookPath(home))
	if err != nil || !strings.Contains(string(raw), "'"+executable+"' hook claude") {
		t.Fatalf("claude hook not installed: %v %s", err, raw)
	}
	if len(calls) != 2 || !strings.Contains(output.String(), "hook installed") {
		t.Fatalf("unexpected calls or output: %v %s", calls, output.String())
	}
}
