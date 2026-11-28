package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type rehearsalDaemon struct {
	Context  string `json:"context,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	ID       string `json:"id,omitempty"`
	Platform string `json:"platform,omitempty"`
	Version  string `json:"version,omitempty"`
}

var dockerContextName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
var dockerDaemonID = regexp.MustCompile(`^[a-zA-Z0-9:-]{8,128}$`)

func detectRehearsalDaemon(ctx context.Context) (rehearsalDaemon, error) {
	name, err := exec.CommandContext(ctx, "docker", "context", "show").Output()
	daemon := rehearsalDaemon{Context: strings.TrimSpace(string(name))}
	if err != nil || !dockerContextName.MatchString(daemon.Context) {
		return daemon, blocker("DOCKER_CONTEXT_INVALID", "Select a local Docker context.")
	}
	endpoint, err := localDockerEndpoint(ctx)
	if err != nil {
		return daemon, blocker("DOCKER_CONTEXT_UNSUPPORTED", "Select a local Unix socket. On WSL 2, enable Docker Desktop integration for this distribution and select its Unix socket.")
	}
	socket, err := filepath.EvalSymlinks(strings.TrimPrefix(endpoint, "unix://"))
	if err != nil {
		return daemon, blocker("DOCKER_DAEMON_UNAVAILABLE", "Start local Docker and check your access to its Unix socket.")
	}
	info, err := os.Stat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return daemon, blocker("DOCKER_DAEMON_UNAVAILABLE", "Select the local Docker Unix socket and check daemon access.")
	}
	daemon.Endpoint = "unix://" + socket
	facts, err := daemon.facts(ctx)
	if err != nil {
		return daemon, err
	}
	daemon.ID, daemon.Platform, daemon.Version = facts.ID, facts.Platform, facts.Version
	return daemon, nil
}

func (daemon rehearsalDaemon) facts(ctx context.Context) (rehearsalDaemon, error) {
	if !strings.HasPrefix(daemon.Endpoint, "unix:///") {
		return rehearsalDaemon{}, blocker("DOCKER_CONTEXT_UNSUPPORTED", "Select a local Unix Docker socket.")
	}
	output, err := daemon.output(ctx, "info", "--format", "{{json .}}")
	var info struct{ ID, Name, OSType, OperatingSystem, ServerVersion string }
	if err != nil || json.Unmarshal(output, &info) != nil || !dockerDaemonID.MatchString(info.ID) {
		return rehearsalDaemon{}, blocker("DOCKER_DAEMON_UNAVAILABLE", "Start the local Docker daemon and check permission to use its Unix socket.")
	}
	localName, _ := os.Hostname()
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	desktop := strings.HasPrefix(info.OperatingSystem, "Docker Desktop")
	switch {
	case info.OSType == "linux" && desktop && strings.Contains(strings.ToLower(string(kernel)), "wsl2"):
		daemon.Platform = "docker-desktop-wsl2"
	case info.OSType == "linux" && !desktop && info.Name == localName:
		daemon.Platform = "linux"
	default:
		return rehearsalDaemon{}, blocker("DOCKER_PLATFORM_UNSUPPORTED", "Use the native Linux daemon on this Host or the integrated Docker Desktop WSL 2 socket.")
	}
	daemon.ID = info.ID
	daemon.Version = string(toolVersion.FindString(info.ServerVersion))
	return daemon, nil
}

func (daemon rehearsalDaemon) command(ctx context.Context, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "docker", args...)
	command.WaitDelay = 2 * time.Second
	command.Env = make([]string, 0, len(os.Environ())+1)
	for _, value := range os.Environ() {
		if strings.HasPrefix(value, "DOCKER_CONTEXT=") || strings.HasPrefix(value, "DOCKER_HOST=") || strings.HasPrefix(value, "COMPOSE_") {
			continue
		}
		command.Env = append(command.Env, value)
	}
	command.Env = append(command.Env, "DOCKER_HOST="+daemon.Endpoint)
	return command
}

func (daemon rehearsalDaemon) output(ctx context.Context, args ...string) ([]byte, error) {
	return daemon.command(ctx, args...).Output()
}

func (daemon rehearsalDaemon) combined(ctx context.Context, args ...string) ([]byte, error) {
	return daemon.command(ctx, args...).CombinedOutput()
}

func (run *rehearsal) startServices(ctx context.Context, services ...string) error {
	if err := run.checkOwnership(ctx, true); err != nil {
		return err
	}
	args := append([]string{"up", "-d", "--no-deps"}, services...)
	output, err := runDockerCompose(ctx, run.plan, args...)
	if err != nil {
		if strings.Contains(strings.ToLower(string(output)), "port is already allocated") || strings.Contains(strings.ToLower(string(output)), "address already in use") {
			return blocker("LOOPBACK_PORT_COLLISION", "A loopback port was occupied before Docker bound it. Retry to allocate a new port.")
		}
		return rehearsalFailed("SERVICE_START_FAILED", "Docker could not start "+strings.Join(services, ", ")+". Check pinned image availability, Docker resources and bind mounts.")
	}
	return nil
}

func (run *rehearsal) checkPorts(ctx context.Context, service, logicalName string, target int) error {
	expected := fmt.Sprintf("127.0.0.1:%d", run.report.Ports[logicalName])
	bound, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := runDockerCompose(bound, run.plan, "port", service, fmt.Sprint(target))
	if err != nil || strings.TrimSpace(string(output)) != expected {
		return rehearsalFailed("LOOPBACK_PORT_UNCONFIRMED", "Docker did not report the expected loopback publication for "+logicalName+".")
	}
	return nil
}

func (run *rehearsal) checkVPNPair(ctx context.Context) error {
	if err := run.checkOwnership(ctx, true); err != nil {
		return err
	}
	for _, name := range []string{"gluetun", "qbittorrent"} {
		output, err := runDockerCompose(ctx, run.plan, "ps", "--status", "running", "-q", name)
		id := strings.TrimSpace(string(output))
		if err != nil || !dockerResourceID.MatchString(id) {
			return rehearsalFailed("VPN_PAIR_UNCONFIRMED", "The disposable VPN pair must be running before the controlled interruption.")
		}
		container, err := run.owner.identify(ctx, "container", id)
		if err != nil || !container.owned {
			return rehearsalFailed("VPN_PAIR_UNCONFIRMED", "Confirm the ownership of the running disposable VPN pair.")
		}
	}
	return nil
}
