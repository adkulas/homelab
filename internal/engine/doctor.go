package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/adkulas/homelab/internal/config"
	"github.com/adkulas/homelab/internal/qbittorrent"
	"github.com/adkulas/homelab/internal/shelfarr"
)

const doctorSchemaVersion = "homelab.media-stack/doctor/v1alpha1"

const doctorProbeTimeout = 2 * time.Minute

type DoctorRequest struct {
	environment, configPath, versionsPath string
	deployment                            *Deployment
}

type Diagnostic struct {
	Code        string `json:"code"`
	Status      string `json:"status"`
	Severity    string `json:"severity"`
	Environment string `json:"environment"`
	Subject     string `json:"subject"`
	Explanation string `json:"explanation"`
	Remedy      string `json:"remedy"`
	Retryable   bool   `json:"retryable"`
}

type DoctorReport struct {
	SchemaVersion string       `json:"schemaVersion"`
	Environment   string       `json:"environment"`
	Diagnostics   []Diagnostic `json:"diagnostics"`
}

func NewDoctorRequest(workingDirectory, environment, configPath string) (DoctorRequest, error) {
	plan, err := NewPlanRequest(workingDirectory, environment, configPath)
	if err != nil {
		return DoctorRequest{}, err
	}
	return DoctorRequest{environment: environment, configPath: plan.configPath, versionsPath: plan.versionsPath}, nil
}

func (report DoctorReport) Failed() bool {
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Status == "fail" {
			return true
		}
	}
	return false
}

func (localEngine) Doctor(ctx context.Context, request DoctorRequest) (DoctorReport, error) {
	declared, err := request.load()
	if err != nil {
		return DoctorReport{}, err
	}
	if err := declared.ValidateEnvironment(request.environment); err != nil {
		return DoctorReport{}, err
	}
	versions, err := config.LoadVersions(request.versionsPath)
	if err != nil {
		return DoctorReport{}, err
	}
	environment := declared.Spec.Environments[request.environment]

	vpn := declared.Spec.Acquisition.VPN
	report := DoctorReport{SchemaVersion: doctorSchemaVersion, Environment: request.environment}
	add := func(code, subject, remedy string, passed bool) {
		status, severity, explanation := "pass", "info", subject+" is available"
		if !passed {
			status, severity, explanation = "fail", "error", subject+" is unavailable or unsupported"
		}
		report.Diagnostics = append(report.Diagnostics, Diagnostic{Code: code, Status: status, Severity: severity,
			Environment: request.environment, Subject: subject, Explanation: explanation, Remedy: remedy, Retryable: !passed})
	}
	add("PREFLIGHT_PLATFORM_UNSUPPORTED", "supported Ubuntu or WSL2 host", "Run inside Ubuntu or a WSL2 distribution integrated with Docker Desktop.", supportedPlatform())
	dockerAvailable := runQuiet(ctx, "docker", "version")
	add("DEPENDENCY_DOCKER_UNAVAILABLE", "Docker Engine", "Install Docker Engine or enable Docker Desktop WSL integration.", dockerAvailable)
	add("DEPENDENCY_COMPOSE_UNAVAILABLE", "Docker Compose", "Install or enable the Docker Compose v2 plugin.", runQuiet(ctx, "docker", "compose", "version"))
	add("DEPENDENCY_SOPS_UNAVAILABLE", "SOPS", "Install SOPS and ensure it is on PATH.", runQuiet(ctx, "sops", "--version"))
	add("DEPENDENCY_AGE_UNAVAILABLE", "age", "Install age and ensure it is on PATH.", runQuiet(ctx, "age", "--version"))
	report.Diagnostics = append(report.Diagnostics, doctorHardwareTranscodingDiagnostic(ctx, request.environment, environment.HardwareTranscoding, versions.Images["jellyfin"]))
	secrets, secretErr := decryptSelectedEnvironmentSecrets(ctx, request.configPath, environment)
	add("SECRET_DECRYPT_FAILED", "selected Environment secret decryption", "Install the matching age identity and verify the SOPS document can be decrypted.", secretErr == nil)
	if secretErr == nil && !shelfarr.AcceptsInitialPassword(secrets.Jellyfin.Password) {
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: "PREFLIGHT_SHELFARR_INITIAL_PASSWORD", Status: "warn", Severity: "warning",
			Environment: request.environment, Subject: "Shelfarr first-run household password",
			Explanation: shelfarr.PasswordRequirement, Remedy: shelfarr.PasswordRemedy,
		})
	}
	books := filepath.Join(environment.DataRoot, "books")
	add("PREFLIGHT_CALIBRE_INTAKE", "Calibre ebook intake, library and converter", "Run init for this Environment, check book directory permissions, and verify the pinned Calibre image.", runDockerProbeQuiet(ctx, "--user", fmt.Sprintf("%d:%d", declared.Spec.Defaults.RuntimeUID, declared.Spec.Defaults.RuntimeGID), "--mount", "type=bind,source="+books+",target=/books", "--entrypoint", "/bin/sh", versions.Images["calibre-web"], "-ec", "for d in /books/ebooks/ready /books/ebooks/inbox /books/ebooks/.intake /books/calibre; do test -d \"$d\" && test -w \"$d\" && test -x \"$d\" || exit 1; done; /app/calibre/ebook-convert --version"))
	image := versions.Images["gluetun"]
	add("PREFLIGHT_TUN_UNAVAILABLE", "/dev/net/tun in the pinned Gluetun image", "Enable the TUN device for Docker and rerun doctor.", runDockerProbeQuiet(ctx, "--device", "/dev/net/tun", "--entrypoint", "/bin/sh", image, "-c", "test -c /dev/net/tun"))
	add("PREFLIGHT_NET_ADMIN_UNAVAILABLE", "NET_ADMIN for the pinned Gluetun image", "Allow Docker to grant NET_ADMIN to the Gluetun container.", runDockerProbeQuiet(ctx, "--cap-add", "NET_ADMIN", "--entrypoint", "/bin/sh", image, "-c", "ip link add ms-doctor type dummy && ip link delete ms-doctor"))
	filterArguments := []string{"-e", "VPN_SERVICE_PROVIDER=nordvpn", "-e", "VPN_TYPE=openvpn", "-e", "OPENVPN_PROTOCOL=" + vpn.OpenVPNProtocol}
	if len(vpn.Server.Countries) > 0 {
		filterArguments = append(filterArguments, "-e", "SERVER_COUNTRIES="+strings.Join(vpn.Server.Countries, ","))
	}
	if len(vpn.Server.Categories) > 0 {
		filterArguments = append(filterArguments, "-e", "SERVER_CATEGORIES="+strings.Join(vpn.Server.Categories, ","))
	}
	filterArguments = append(filterArguments, image, "format-servers", "-nordvpn")
	validFilter := vpn.Provider == "nordvpn" && vpn.Protocol == "openvpn" && (vpn.OpenVPNProtocol == "udp" || vpn.OpenVPNProtocol == "tcp") && len(vpn.Server.Countries) > 0
	add("PREFLIGHT_VPN_FILTER_UNSUPPORTED", "declared NordVPN OpenVPN server filters", "Choose protocol, country, and category values supported by the pinned Gluetun catalogue.", validFilter && runDockerProbeNonEmpty(ctx, filterArguments...))
	qbittorrentErr := fmt.Errorf("Docker Engine is unavailable")
	if dockerAvailable {
		qbittorrentErr = doctorQBittorrentBootstrap(ctx, versions.Images["qbittorrent"], declared.Spec.Defaults.RuntimeUID, declared.Spec.Defaults.RuntimeGID)
	}
	qbittorrentDiagnostic := Diagnostic{
		Code: "PREFLIGHT_QBITTORRENT_BOOTSTRAP_UNSUPPORTED", Status: "pass", Severity: "info", Environment: request.environment,
		Subject:     "pinned qBittorrent bootstrap, declared authentication, restart, and application-network peer contract",
		Explanation: "pinned qBittorrent authentication contract is supported",
		Remedy:      "Inspect the pinned image bootstrap logs and API contract; correct the canonical Web UI port or select a proven immutable image digest.",
	}
	if qbittorrentErr != nil {
		switch {
		case errors.Is(qbittorrentErr, qbittorrent.ErrReadinessTimeout):
			qbittorrentDiagnostic.Code = "PREFLIGHT_QBITTORRENT_API_READINESS_TIMEOUT"
		case errors.Is(qbittorrentErr, qbittorrent.ErrCurrentStartCredentialMissing):
			qbittorrentDiagnostic.Code = "PREFLIGHT_QBITTORRENT_BOOTSTRAP_CREDENTIAL_MISSING"
		case errors.Is(qbittorrentErr, qbittorrent.ErrAuthenticationRejected), errors.Is(qbittorrentErr, qbittorrent.ErrCredentialDrift), errors.Is(qbittorrentErr, qbittorrent.ErrBootstrapCredentialRejected):
			qbittorrentDiagnostic.Code = "PREFLIGHT_QBITTORRENT_AUTH_REJECTED"
		case errors.Is(qbittorrentErr, qbittorrent.ErrProtectedObservation):
			qbittorrentDiagnostic.Code = "PREFLIGHT_QBITTORRENT_PROTECTED_API_FAILED"
		case errors.Is(qbittorrentErr, qbittorrent.ErrUnsupportedLoginResponse):
			qbittorrentDiagnostic.Code = "PREFLIGHT_QBITTORRENT_LOGIN_UNSUPPORTED"
		}
		qbittorrentDiagnostic.Status = "fail"
		qbittorrentDiagnostic.Severity = "error"
		qbittorrentDiagnostic.Explanation = "pinned qBittorrent authentication contract is unsupported: " + qbittorrentErr.Error()
		qbittorrentDiagnostic.Retryable = true
	}
	report.Diagnostics = append(report.Diagnostics, qbittorrentDiagnostic)
	add("PREFLIGHT_AUDIOBOOK_LIBRARY", "readable Audiobookshelf library", "Run init for this Environment and grant read and directory traversal access to books/audiobooks.", runDockerProbeQuiet(ctx, "--mount", "type=bind,source="+filepath.Join(environment.DataRoot, "books", "audiobooks")+",target=/audiobooks,readonly", "--entrypoint", "/bin/sh", versions.Images["audiobookshelf"], "-ec", "test -r /audiobooks && test -x /audiobooks"))
	report.Diagnostics = append(report.Diagnostics, storageDiagnostics(ctx, request.environment, environment.DataRoot,
		declared.Spec.Defaults.RuntimeUID, declared.Spec.Defaults.RuntimeGID, versions.Images)...)
	return report, nil
}

func runQuiet(ctx context.Context, name string, arguments ...string) bool {
	command := exec.CommandContext(ctx, name, arguments...)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	return command.Run() == nil
}

func runNonEmpty(ctx context.Context, name string, arguments ...string) bool {
	command := exec.CommandContext(ctx, name, arguments...)
	command.Stderr = io.Discard
	output, err := command.Output()
	return err == nil && len(strings.TrimSpace(string(output))) > 0
}

func runDockerProbeQuiet(ctx context.Context, arguments ...string) bool {
	probeContext, cancel := context.WithTimeout(ctx, doctorProbeTimeout)
	defer cancel()
	return runQuiet(probeContext, "docker", dockerProbeArguments(arguments...)...)
}

func runDockerProbeNonEmpty(ctx context.Context, arguments ...string) bool {
	probeContext, cancel := context.WithTimeout(ctx, doctorProbeTimeout)
	defer cancel()
	return runNonEmpty(probeContext, "docker", dockerProbeArguments(arguments...)...)
}

func dockerProbeArguments(arguments ...string) []string {
	return append([]string{"run", "--rm", "--no-healthcheck"}, arguments...)
}

func supportedPlatform() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if contents, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil && strings.Contains(strings.ToLower(string(contents)), "microsoft") {
		lower := strings.ToLower(string(contents))
		return strings.Contains(lower, "wsl2") || strings.Contains(lower, "microsoft-standard")
	}
	contents, err := os.ReadFile("/etc/os-release")
	return err == nil && strings.Contains(strings.ToLower(string(contents)), "id=ubuntu")
}
