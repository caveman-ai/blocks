package install

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestMain lets a copy of this test binary stand in for caveman-blocks.exe: it prints its arguments.
func TestMain(m *testing.M) {
	if os.Getenv("CAVEMAN_BLOCKS_TEST_ECHO") != "" {
		fmt.Println(strings.Join(os.Args[1:], " "))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestCodexCommandRunsOnWindows installs over the entry earlier versions wrote, runs the new command in each
// shell Codex may use (its command_runner.rs: PowerShell -Command, or cmd /C with the line in quotes), then uninstalls.
func TestCodexCommandRunsOnWindows(t *testing.T) {
	t.Setenv("CAVEMAN_BLOCKS_TEST_ECHO", "1")
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	f, err := For("codex-hooks")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"plain", "Jane O'Doe (x86) & co"} {
		exe := filepath.Join(t.TempDir(), dir, "caveman-blocks.exe")
		if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exe, self, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "hooks.json")
		old := marshal(quote(exe) + " hook --harness claude")
		if err := os.WriteFile(path, []byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":`+string(old)+`,"timeout":5}]}]}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if ok, got, err := f.Status(path); !ok || got != exe || err != nil {
			t.Fatalf("status of the old entry: %v %q %v", ok, got, err)
		}
		if _, err := f.Install(path, exe); err != nil {
			t.Fatal(err)
		}
		if ok, got, err := f.Status(path); !ok || got != exe || err != nil {
			t.Fatalf("status: %v %q %v", ok, got, err)
		}
		command := codexCommand(t, path)
		for _, shell := range []string{"pwsh", "powershell", "cmd"} {
			t.Run(dir+"/"+shell, func(t *testing.T) {
				bin, err := exec.LookPath(shell)
				if err != nil {
					t.Skip(err)
				}
				cmd := exec.Command(bin, "-NoProfile", "-Command", command)
				if shell == "cmd" {
					cmd = exec.Command(bin)
					cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /C "` + command + `"`}
				}
				out, err := cmd.CombinedOutput()
				if got := strings.TrimSpace(string(out)); err != nil || got != "hook --harness claude" {
					t.Errorf("%s\n%v: %s", command, err, got)
				}
			})
		}
		c, err := f.Uninstall(path)
		mustChange(t, true, c, err)
		expect(t, path, []byte("{}\n"))
	}
}

// codexCommand is the command of the one entry in the hooks file at path.
func codexCommand(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct{ Hooks []cmdHook }
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if e := doc.Hooks["PreToolUse"]; len(e) != 1 || len(e[0].Hooks) != 1 {
		t.Fatalf("want one entry:\n%s", b)
	}
	return doc.Hooks["PreToolUse"][0].Hooks[0].Command
}
