package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/adkulas/homelab/internal/config"
)

const (
	rehearsalSchema = "homelab.media-stack/rehearsal/v1alpha1"
	rehearsalPrefix = "media-rehearsal-"
	rehearsalLabel  = "com.homelab.media-rehearsal.run"
)

type RehearsalOptions struct {
	Root, Site, Instance, Scenario string
	Live, VPNOnly                  bool
	Output                         io.Writer
	Resolve                        func(context.Context) (*Deployment, error)
}

type rehearsalPhase struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Code      string `json:"code,omitempty"`
	Detail    string `json:"detail,omitempty"`
	ElapsedMS int64  `json:"elapsedMs"`
}

type rehearsalReport struct {
	SchemaVersion       string            `json:"schemaVersion"`
	RunID               string            `json:"runId"`
	Project             string            `json:"project"`
	Site                string            `json:"site"`
	StackInstance       string            `json:"stackInstance"`
	Scenario            string            `json:"scenario"`
	Mode                string            `json:"mode"`
	Environment         string            `json:"environment"`
	RunnerRevision      string            `json:"runnerRevision,omitempty"`
	RunnerDigest        string            `json:"runnerDigest,omitempty"`
	RunnerDirty         *bool             `json:"runnerDirty,omitempty"`
	FixtureDigest       string            `json:"fixtureDigest,omitempty"`
	Revision            string            `json:"revision,omitempty"`
	Dirty               *bool             `json:"dirty,omitempty"`
	ConfigurationDigest string            `json:"configurationDigest,omitempty"`
	PlanDigest          string            `json:"planDigest,omitempty"`
	PinsDigest          string            `json:"pinsDigest,omitempty"`
	Images              map[string]string `json:"images,omitempty"`
	Tools               map[string]string `json:"tools"`
	Docker              rehearsalDaemon   `json:"docker"`
	Ports               map[string]int    `json:"loopbackPorts,omitempty"`
	Phases              []rehearsalPhase  `json:"phases"`
	Result              string            `json:"result"`
	Cleanup             rehearsalCleanup  `json:"cleanup"`
	Evidence            []string          `json:"evidence"`
}

type rehearsal struct {
	options   RehearsalOptions
	directory string
	working   string
	owner     rehearsalOwner
	report    rehearsalReport
	request   PlanRequest
	plan      Plan
	secrets   environmentSecrets
	leases    map[string]net.Listener
	scenario  rehearsalScenario
}

type rehearsalScenario interface {
	services() []string
	tools() []rehearsalTool
	configure(*rehearsal, map[string]map[string]any, map[string]any) error
	start(context.Context, *rehearsal) error
	fixtures(context.Context, *rehearsal) error
	verify(context.Context, *rehearsal) (bool, error)
}

type rehearsalFailure struct {
	code, detail string
	prerequisite bool
}

func (failure *rehearsalFailure) Error() string { return failure.code + " " + failure.detail }

func blocker(code, detail string) error {
	return &rehearsalFailure{code: code, detail: detail, prerequisite: true}
}

func rehearsalFailed(code, detail string) error {
	return &rehearsalFailure{code: code, detail: detail}
}

func RunRehearsal(ctx context.Context, options RehearsalOptions) (string, string, error) {
	var scenario rehearsalScenario
	switch options.Scenario {
	case "audiobook":
		scenario = &bookRehearsal{}
	case "ebook":
		scenario = &bookRehearsal{ebooks: true}
	default:
		return "", "", fmt.Errorf("unknown rehearsal scenario")
	}
	id, err := randomRehearsalID()
	if err != nil {
		return "", "", err
	}
	project := rehearsalPrefix + id
	directory := filepath.Join(os.TempDir(), project)
	if err := os.Mkdir(directory, 0o700); err != nil {
		return "", "", fmt.Errorf("create a fresh private rehearsal directory: %w", err)
	}
	working := filepath.Join(directory, "work")
	mode := "preflight"
	if options.Live {
		mode = "live"
		if options.VPNOnly {
			mode = "vpn-only"
		}
	}
	run := &rehearsal{
		options: options, directory: directory, working: working, scenario: scenario,
		owner: rehearsalOwner{SchemaVersion: rehearsalSchema, RunID: id, Project: project},
		report: rehearsalReport{
			SchemaVersion: rehearsalSchema, RunID: id, Project: project, Mode: mode,
			Environment: "staging", Site: options.Site, StackInstance: options.Instance, Scenario: options.Scenario,
			Tools: map[string]string{}, Evidence: []string{"report.json"},
		},
	}
	lock, err := rehearsalLock(directory)
	if err != nil {
		return directory, "blocked", err
	}
	defer lock.Close()

	for _, name := range []string{"validate", "vpn", "dependencies", "fixtures", "verify", "cleanup"} {
		run.report.Phases = append(run.report.Phases, rehearsalPhase{Name: name, Status: "skipped"})
	}
	warning := false
	err = run.phase(ctx, 2*time.Minute, 0, run.validate)
	if err == nil && options.Live {
		fmt.Fprintf(options.Output, "%s/%s staging on Docker context %s at %s (pins %s), project %s\n",
			options.Site, options.Instance, run.report.Docker.Context, run.report.Revision, run.report.PinsDigest, project)
		fmt.Fprintf(options.Output, "Evidence directory %s\n", directory)
		err = run.phase(ctx, 3*time.Minute, 1, run.proveVPN)
		if err == nil && !options.VPNOnly {
			err = run.phase(ctx, 5*time.Minute, 2, func(ctx context.Context) error { return scenario.start(ctx, run) })
		}
		if err == nil && !options.VPNOnly {
			err = run.phase(ctx, 3*time.Minute, 3, func(ctx context.Context) error { return scenario.fixtures(ctx, run) })
		}
		if err == nil && !options.VPNOnly {
			err = run.phase(ctx, 15*time.Minute, 4, func(ctx context.Context) error {
				var verifyErr error
				warning, verifyErr = scenario.verify(ctx, run)
				return verifyErr
			})
		}
	}
	if ctx.Err() != nil {
		err = rehearsalFailed("REHEARSAL_CANCELLED", "The run was interrupted.")
	}
	run.report.Result = "passed"
	switch {
	case ctx.Err() != nil:
		run.report.Result = "cancelled"
	case err != nil:
		run.report.Result = "failed"
		var failure *rehearsalFailure
		if errors.As(err, &failure) && failure.prerequisite {
			run.report.Result = "blocked"
		}
	case !options.Live:
		run.report.Result = "preflight-passed"
	case options.VPNOnly:
		run.report.Result = "vpn-probe-passed"
	case warning:
		run.report.Result = "passed-with-warnings"
	}
	cleanErr := run.phase(context.Background(), 90*time.Second, 5, func(ctx context.Context) error {
		run.releasePorts()
		run.report.Cleanup = cleanupRehearsal(ctx, run.directory, run.owner)
		if run.report.Cleanup.Status != "complete" {
			return rehearsalFailed("CLEANUP_INCOMPLETE", "Retry cleanup with this run's evidence directory.")
		}
		return nil
	})
	if cleanErr != nil && err == nil {
		run.report.Result = "cleanup-incomplete"
		err = cleanErr
	}
	if reportErr := writeRehearsalJSON(directory, "report.json", run.report); reportErr != nil {
		err = errors.Join(err, fmt.Errorf("save rehearsal report: %w", reportErr))
		return directory, "report-incomplete", err
	}
	return directory, run.report.Result, err
}

func (run *rehearsal) phase(ctx context.Context, timeout time.Duration, index int, perform func(context.Context) error) error {
	start := time.Now()
	phase := &run.report.Phases[index]
	fmt.Fprintf(run.options.Output, "Rehearsal %s\n", phase.Name)
	bound, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := perform(bound)
	if err == nil && bound.Err() != nil {
		err = bound.Err()
	}
	phase.ElapsedMS = time.Since(start).Milliseconds()
	phase.Status = "pass"
	if err == nil {
		return nil
	}
	phase.Status = "fail"
	switch {
	case ctx.Err() != nil:
		phase.Status = "cancelled"
		err = rehearsalFailed("REHEARSAL_CANCELLED", "The run was interrupted.")
	case bound.Err() != nil:
		err = rehearsalFailed("REHEARSAL_PHASE_TIMEOUT", "The "+phase.Name+" phase exceeded its deadline.")
	}
	var failure *rehearsalFailure
	if !errors.As(err, &failure) {
		failure = &rehearsalFailure{code: "REHEARSAL_" + strings.ToUpper(phase.Name) + "_FAILED", detail: "Check the " + phase.Name + " prerequisites and retry."}
	}
	phase.Code, phase.Detail = failure.code, failure.detail
	return failure
}

type rehearsalTool struct {
	name, install, versionArg string
}

var toolVersion = regexp.MustCompile(`[0-9]+\.[0-9]+(?:\.[0-9]+)?`)
var gitRevision = regexp.MustCompile(`^[a-f0-9]{40,64}$`)

func (run *rehearsal) validate(ctx context.Context) error {
	tools := []rehearsalTool{
		{"git", "Install Git and run from a Git checkout.", "--version"},
		{"docker", "Install Docker Engine with the Compose plugin, or enable Docker Desktop WSL 2 integration.", "--version"},
		{"sops", "Install SOPS (CI uses 3.13.3) and configure the selected Site's age identity.", "--version"},
	}
	if !run.options.VPNOnly {
		tools = append(tools, run.scenario.tools()...)
	}
	for _, tool := range tools {
		if _, err := exec.LookPath(tool.name); err != nil {
			return blocker("TOOL_MISSING", tool.install)
		}
		command := exec.CommandContext(ctx, tool.name, tool.versionArg)
		if tool.name == "sops" {
			command.Env = append(os.Environ(), "SOPS_DISABLE_VERSION_CHECK=true")
		}
		version, err := command.Output()
		if match := toolVersion.Find(version); err == nil && len(match) > 0 {
			run.report.Tools[tool.name] = string(match)
		} else {
			return blocker("TOOL_UNAVAILABLE", tool.install)
		}
	}
	revision, err := exec.CommandContext(ctx, "git", "-C", run.options.Root, "rev-parse", "--verify", "HEAD").Output()
	if err != nil || !gitRevision.MatchString(strings.TrimSpace(string(revision))) {
		return blocker("CHECKOUT_UNAVAILABLE", "Run from a Git checkout with a valid HEAD.")
	}
	changes, err := exec.CommandContext(ctx, "git", "-C", run.options.Root, "status", "--porcelain", "--untracked-files=normal").Output()
	if err != nil {
		return blocker("CHECKOUT_UNAVAILABLE", "Check Git working tree access.")
	}
	dirty := len(changes) != 0
	run.report.Revision, run.report.Dirty = strings.TrimSpace(string(revision)), &dirty
	if binary, err := os.Executable(); err == nil {
		run.report.RunnerDigest = fileDigest(binary)
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		run.report.Tools["go"] = toolVersion.FindString(build.GoVersion)
		for _, setting := range build.Settings {
			switch setting.Key {
			case "vcs.revision":
				run.report.RunnerRevision = setting.Value
			case "vcs.modified":
				modified := setting.Value == "true"
				run.report.RunnerDirty = &modified
			}
		}
	}
	if run.report.RunnerRevision != "" && run.report.RunnerRevision != run.report.Revision {
		return blocker("RUNNER_CHECKOUT_MISMATCH", "Build the Media Stack CLI again from the checkout under rehearsal.")
	}

	daemon, err := detectRehearsalDaemon(ctx)
	if err != nil {
		return err
	}
	run.owner.Daemon, run.report.Docker = daemon, daemon
	compose, err := daemon.output(ctx, "compose", "version", "--short")
	version := toolVersion.FindString(string(compose))
	first, _, _ := strings.Cut(version, ".")
	major, _ := strconv.Atoi(first)
	if err == nil && major >= 2 {
		run.report.Tools["compose"] = version
	} else {
		return blocker("COMPOSE_UNAVAILABLE", "Install the Docker Compose v2 or newer plugin.")
	}
	if err := run.checkOwnership(ctx, false); err != nil {
		return err
	}

	deployment, err := run.options.Resolve(ctx)
	if err != nil || deployment == nil || deployment.Declared.ValidateEnvironment("staging") != nil {
		return blocker("STAGING_SELECTION_INVALID", "Check the explicit Site, Stack Instance, and Staging declarations and Site inputs.")
	}
	source := deployment.Declared.Spec.Environments["staging"]
	scope := config.SecretScope{Site: run.options.Site, Instance: run.options.Instance, Environment: "staging"}
	if source.SecretScope == nil || *source.SecretScope != scope || source.VPNSecretsFile == "" {
		return blocker("CREDENTIAL_SCOPE_INVALID", "Select Staging with an explicit Site-owned VPN credential reference.")
	}
	var vpn siteVPNSecretDocument
	if err := readSecretDocument(ctx, source.VPNSecretsFile, &vpn); err != nil {
		return blocker("VPN_DECRYPT_FAILED", "Make the selected Site's age identity available to SOPS.")
	}
	credentials, err := siteVPNCredentials(vpn, scope.Site)
	if err != nil {
		return blocker("CREDENTIAL_SCOPE_INVALID", "Check the Site identity and NordVPN service credential fields in the subscription document.")
	}
	run.secrets.OpenVPN = credentials
	run.report.ConfigurationDigest = checksum(deployment.ConfigurationIdentity)
	if err := os.Mkdir(run.working, 0o700); err != nil {
		return blocker("WORK_ROOT_UNAVAILABLE", "Use a writable private temporary directory shared with the local Docker daemon.")
	}
	if err := run.render(ctx, deployment); err != nil {
		return err
	}
	return nil
}

func (run *rehearsal) proveVPN(ctx context.Context) error {
	if err := run.checkOwnership(ctx, false); err != nil {
		return err
	}
	run.owner.Started = true
	if err := writeRehearsalJSON(run.directory, "ownership.json", run.owner); err != nil {
		run.owner.Started = false
		return blocker("OWNERSHIP_WRITE_FAILED", "Record the run ownership before starting Docker resources.")
	}
	run.report.Evidence = append(run.report.Evidence, "ownership.json")
	for name, value := range map[string]string{"openvpn_user": run.secrets.OpenVPN.Username, "openvpn_password": run.secrets.OpenVPN.Password} {
		if err := os.WriteFile(filepath.Join(run.working, "secrets", name), []byte(value+"\n"), 0o600); err != nil {
			return blocker("RUNTIME_SECRETS_UNAVAILABLE", "Use a writable private run directory for VPN inputs.")
		}
	}

	tun, err := run.report.Docker.combined(ctx, "run", "--rm", "--pull", "missing",
		"--name", run.owner.Project+"-tun", "--label", rehearsalLabel+"="+run.owner.RunID,
		"--network", "none", "--no-healthcheck", "--device", "/dev/net/tun", "--cap-add", "NET_ADMIN",
		"--entrypoint", "/bin/sh", run.report.Images["gluetun"], "-c",
		"test -c /dev/net/tun || exit 42; ip link add rehearsal-probe type dummy && ip link delete rehearsal-probe || exit 43")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 43 {
			return blocker("NET_ADMIN_UNAVAILABLE", "Allow the local Docker daemon to grant Gluetun NET_ADMIN and create a probe interface.")
		}
		if (errors.As(err, &exit) && exit.ExitCode() == 42) || strings.Contains(strings.ToLower(string(tun)), "/dev/net/tun") {
			return blocker("TUN_UNAVAILABLE", "Enable /dev/net/tun in the local Docker daemon and rerun the live probe.")
		}
		return blocker("TUN_PROBE_FAILED", "Check access to the pinned Gluetun image and Docker device mapping.")
	}
	run.releasePort("qbittorrent")
	if err := run.startServices(ctx, "gluetun"); err != nil {
		return err
	}
	if err := run.checkPorts(ctx, "gluetun", "qbittorrent", run.report.Ports["qbittorrent"]); err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	for {
		healthy, err := gluetunHealthy(wait, run.plan)
		if err == nil && healthy {
			return nil
		}
		logs, _ := runDockerCompose(wait, run.plan, "logs", "--no-color", "--tail", "80", "gluetun")
		if credentialFailure(logs) {
			return rehearsalFailed("VPN_AUTH_REJECTED", "Gluetun reported authentication rejection with the declared VPN settings. Check the Site subscription and service credentials.")
		}
		if !rehearsalPause(wait) {
			return rehearsalFailed("VPN_UNHEALTHY", "Gluetun did not become healthy with the declared VPN settings within 120 seconds.")
		}
	}
}

func rehearsalPause(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(time.Second):
		return true
	}
}

func (run *rehearsal) releasePort(service string) {
	if listener := run.leases[service]; listener != nil {
		listener.Close()
		delete(run.leases, service)
	}
}

func (run *rehearsal) releasePorts() {
	for service := range run.leases {
		run.releasePort(service)
	}
}
