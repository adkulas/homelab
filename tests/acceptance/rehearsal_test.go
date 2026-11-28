package acceptance_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRehearsalRejectsUnselectedAndProductionTargets(t *testing.T) {
	binary := buildRehearsalCLI(t)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing selection", nil, "explicit --site, --instance and --scenario"},
		{"Production", []string{"--site", "home", "--instance", "media-homelab", "--scenario", "audiobook", "--environment", "production"}, "requires Staging"},
		{"ambiguous", []string{"--site=example", "--site", "home", "--instance", "media", "--scenario", "audiobook"}, "ambiguous rehearsal selection"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(binary, append([]string{"rehearsal", "live"}, tc.args...)...)
			cmd.Dir = "../.."
			cmd.Env = append(os.Environ(), "DOCKER_HOST=tcp://unsupported.invalid:2375")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("rehearsal output = %s, error = %v, want %q", out, err, tc.want)
			}
		})
	}
}

func TestRehearsalVPNBoundaryAndCleanup(t *testing.T) {
	binary := buildRehearsalCLI(t)
	for _, tc := range []struct {
		mode, result, phase, code string
		exit                      int
	}{
		{"preflight", "preflight-passed", "", "", 0},
		{"remote", "blocked", "validate", "DOCKER_CONTEXT_UNSUPPORTED", 1},
		{"daemon", "blocked", "validate", "DOCKER_DAEMON_UNAVAILABLE", 1},
		{"missing-sops", "blocked", "validate", "TOOL_MISSING", 1},
		{"age", "blocked", "validate", "VPN_DECRYPT_FAILED", 1},
		{"scope", "blocked", "validate", "CREDENTIAL_SCOPE_INVALID", 1},
		{"tun", "blocked", "vpn", "TUN_UNAVAILABLE", 1},
		{"port-race", "blocked", "vpn", "LOOPBACK_PORT_COLLISION", 1},
		{"auth", "failed", "vpn", "VPN_AUTH_REJECTED", 1},
		{"healthy", "vpn-probe-passed", "", "", 0},
		{"retry", "failed", "vpn", "VPN_AUTH_REJECTED", 1},
		{"wait", "cancelled", "vpn", "REHEARSAL_CANCELLED", 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			fake := newRehearsalBoundary(t, binary, tc.mode)
			mode := "live"
			extra := []string{"--vpn-only"}
			if tc.mode == "preflight" {
				mode, extra = "preflight", nil
			}
			cmd := fake.command(append([]string{mode, "--site", "example", "--instance", "media", "--scenario", "audiobook"}, extra...)...)
			var out []byte
			var err error
			if tc.mode == "wait" {
				out, err = cancelRehearsalAfterGluetunStarts(t, cmd, fake.root)
			} else {
				out, err = cmd.CombinedOutput()
			}
			assertRehearsalExit(t, out, err, tc.exit)
			dir := fake.runDirectory(t)
			var report struct {
				Result  string
				Project string
				Phases  []struct{ Name, Status, Code string }
				Cleanup struct {
					Status    string
					Remaining []string
				}
				LoopbackPorts map[string]int
				Evidence      []string
			}
			readRehearsalJSON(t, filepath.Join(dir, "report.json"), &report)
			if report.Result != tc.result || report.Project != filepath.Base(dir) {
				t.Fatalf("result = %q, project = %q, output %s", report.Result, report.Project, out)
			}
			for _, phase := range report.Phases {
				if phase.Name == tc.phase && phase.Code != tc.code {
					t.Fatalf("phase %s code = %q, want %q", phase.Name, phase.Code, tc.code)
				}
				if phase.Name == "verify" && phase.Status != "skipped" {
					t.Fatalf("VPN-only or preflight verification status = %q", phase.Status)
				}
			}
			if tc.mode == "preflight" {
				ports := map[int]bool{}
				for _, port := range report.LoopbackPorts {
					if port < 1 || ports[port] {
						t.Fatalf("loopback port allocation = %v", report.LoopbackPorts)
					}
					ports[port] = true
				}
				if len(ports) != 4 {
					t.Fatalf("loopback port allocation = %v", report.LoopbackPorts)
				}
			}
			calls := readIfPresent(t, filepath.Join(fake.root, "calls.jsonl"))
			if strings.Contains(calls, `"up", "-d", "--no-deps", "qbittorrent"`) ||
				(strings.Contains(calls, `"up"`) && (tc.phase == "validate" || tc.mode == "tun" || tc.mode == "preflight")) {
				t.Fatalf("unexpected application or Gluetun startup\n%s", calls)
			}
			if tc.mode == "healthy" {
				plan := readIfPresent(t, filepath.Join(dir, "compose.yaml"))
				for _, setting := range []string{"OPENVPN_PROTOCOL: udp", "SERVER_CATEGORIES: P2P", "SERVER_COUNTRIES: Canada"} {
					if !strings.Contains(plan, setting) {
						t.Fatalf("VPN plan missing %q", setting)
					}
				}
			}
			if tc.mode == "retry" {
				if report.Cleanup.Status != "incomplete" || len(report.Cleanup.Remaining) == 0 {
					t.Fatalf("initial cleanup = %+v", report.Cleanup)
				}
				fake.mode = "healthy"
				for range 2 {
					out, err := fake.command("cleanup", dir).CombinedOutput()
					assertRehearsalExit(t, out, err, 0)
				}
			} else if report.Cleanup.Status != "complete" {
				t.Fatalf("cleanup = %+v", report.Cleanup)
			}
			for _, path := range []string{filepath.Join(dir, "work"), filepath.Join(fake.root, "gluetun.json")} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("run resource remained at %s", path)
				}
			}
			if _, err := os.Stat(filepath.Join(fake.root, "unrelated.json")); err != nil {
				t.Fatal("unrelated Docker resource was removed")
			}
			for _, name := range report.Evidence {
				checkRehearsalRedaction(t, readIfPresent(t, filepath.Join(dir, name)))
			}
			checkRehearsalRedaction(t, string(out)+calls)
		})
	}
}

func TestRehearsalSimultaneousPreflightsKeepDistinctPortsAndProjects(t *testing.T) {
	fake := newRehearsalBoundary(t, buildRehearsalCLI(t), "simultaneous")
	var commands []*exec.Cmd
	for range 2 {
		cmd := fake.command("preflight", "--site", "example", "--instance", "media", "--scenario", "audiobook")
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill() })
		commands = append(commands, cmd)
	}
	for _, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("simultaneous preflight: %v\n%s", err, cmd.Stdout)
		}
	}
	entries, err := os.ReadDir(fake.work)
	if err != nil || len(entries) != 2 {
		t.Fatalf("run directories = %v, error = %v", entries, err)
	}
	ports := map[int]bool{}
	var firstPins string
	for _, entry := range entries {
		var report struct {
			Result, Project, PinsDigest string
			LoopbackPorts               map[string]int
		}
		readRehearsalJSON(t, filepath.Join(fake.work, entry.Name(), "report.json"), &report)
		if report.Result != "preflight-passed" || report.Project != entry.Name() || report.PinsDigest == "" {
			t.Fatalf("unexpected report %+v", report)
		}
		if firstPins == "" {
			firstPins = report.PinsDigest
		} else if firstPins != report.PinsDigest {
			t.Fatal("pin digest changed between rehearsal projects")
		}
		for _, port := range report.LoopbackPorts {
			if ports[port] {
				t.Fatalf("simultaneous rehearsals allocated the same port %d", port)
			}
			ports[port] = true
		}
	}
	if len(ports) != 8 {
		t.Fatalf("allocated %d distinct loopback ports, want 8", len(ports))
	}
}

func buildRehearsalCLI(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "media-stack")
	cmd := exec.Command("go", "build", "-o", path, "./cmd/media-stack")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build rehearsal CLI: %v\n%s", err, out)
	}
	return path
}

type rehearsalBoundary struct {
	binary, root, tools, work, socket, mode string
}

func newRehearsalBoundary(t *testing.T, binary, mode string) rehearsalBoundary {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python 3 is needed for the rehearsal Docker fixture")
	}
	root, err := os.MkdirTemp("", "rehearsal-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	fake := rehearsalBoundary{binary: binary, root: root, tools: filepath.Join(root, "tools"), work: filepath.Join(root, "runs"), socket: filepath.Join(root, "docker.sock"), mode: mode}
	for _, directory := range []string{fake.tools, fake.work} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("unix", fake.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(git, filepath.Join(fake.tools, "git")); err != nil {
		t.Fatal(err)
	}
	script := readIfPresent(t, "../fixtures/rehearsal/docker.py")
	script = strings.Replace(script, "#!/usr/bin/env python3", "#!"+python, 1)
	writeRehearsalFixture(t, filepath.Join(fake.tools, "docker"), script, 0700)
	writeRehearsalFixture(t, filepath.Join(fake.tools, "curl"), "#!/bin/sh\necho curl 8.0.0\n", 0700)
	if mode != "missing-sops" {
		writeRehearsalFixture(t, filepath.Join(fake.tools, "sops"), `#!/bin/sh
if [ "$1" = --version ]; then echo sops 3.13.3; exit; fi
case "$REHEARSAL_TEST_MODE" in
  age) echo 'identity unavailable: sentinel-vpn-password' >&2; exit 1;;
  scope) site=foreign;;
  *) site=example;;
esac
printf 'site: %s\nnordvpn:\n  openvpn:\n    serviceUsername: sentinel-vpn-user\n    servicePassword: sentinel-vpn-password\n' "$site"
`, 0700)
	}
	writeRehearsalFixture(t, filepath.Join(root, "unrelated.json"), `{"com.docker.compose.project":"media-staging"}`, 0600)
	return fake
}

func (fake rehearsalBoundary) command(args ...string) *exec.Cmd {
	cmd := exec.Command(fake.binary, append([]string{"rehearsal"}, args...)...)
	cmd.Dir = "../.."
	endpoint := "unix://" + fake.socket
	if fake.mode == "remote" {
		endpoint = "tcp://example.invalid:2375"
	}
	for _, value := range os.Environ() {
		if strings.HasPrefix(value, "HOMELAB_REPOSITORY_ROOT=") || strings.HasPrefix(value, "DOCKER_CONTEXT=") || strings.HasPrefix(value, "DOCKER_HOST=") {
			continue
		}
		cmd.Env = append(cmd.Env, value)
	}
	cmd.Env = append(cmd.Env, "PATH="+fake.tools, "TMPDIR="+fake.work, "DOCKER_HOST="+endpoint,
		"REHEARSAL_TEST_MODE="+fake.mode, "REHEARSAL_TEST_STATE="+fake.root)
	return cmd
}

func (fake rehearsalBoundary) runDirectory(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir(fake.work)
	if err != nil || len(entries) != 1 {
		t.Fatalf("run directories = %v, error = %v", entries, err)
	}
	return filepath.Join(fake.work, entries[0].Name())
}

func cancelRehearsalAfterGluetunStarts(t *testing.T, cmd *exec.Cmd, root string) ([]byte, error) {
	t.Helper()
	output, err := os.Create(filepath.Join(root, "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "gluetun.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("did not reach disposable Gluetun startup before cancellation")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	return []byte(readIfPresent(t, output.Name())), err
}

func assertRehearsalExit(t *testing.T, out []byte, err error, want int) {
	t.Helper()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	if code != want {
		t.Fatalf("exit %d, want %d\n%s", code, want, out)
	}
}

func checkRehearsalRedaction(t *testing.T, contents string) {
	t.Helper()
	for _, value := range []string{"sentinel-vpn-user", "sentinel-vpn-password", "sentinel-token", "sentinel-cookie", "203.0.113.44"} {
		if strings.Contains(contents, value) {
			t.Fatalf("shareable material retained %q", value)
		}
	}
}

func readRehearsalJSON(t *testing.T, path string, value any) {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(contents, value); err != nil {
		t.Fatal(err)
	}
}

func readIfPresent(t *testing.T, path string) string {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(contents)
}

func writeRehearsalFixture(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}
