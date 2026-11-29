package engine

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/adkulas/homelab/internal/config"
	"gopkg.in/yaml.v3"
)

type rehearsalCompose struct {
	Name     string                    `yaml:"name"`
	Services map[string]map[string]any `yaml:"services"`
	Volumes  map[string]map[string]any `yaml:"volumes"`
	Networks map[string]map[string]any `yaml:"networks"`
	Secrets  map[string]any            `yaml:"secrets"`
	Configs  map[string]any            `yaml:"configs,omitempty"`
}

func (run *rehearsal) render(ctx context.Context, deployment *Deployment) error {
	declared := deployment.Declared
	env := declared.Spec.Environments["staging"]
	env.ProjectName = run.owner.Project
	env.DataRoot = filepath.Join(run.working, "data")
	env.BackupRoot = filepath.Join(run.working, "backup")
	env.SecretsFile = filepath.Join(run.working, "application-credentials")
	env.HardwareTranscoding = config.HardwareTranscodingDisabled
	env.SeriesAutomation = nil
	declared.Spec.Environments = map[string]config.Environment{"production": declared.Spec.Environments["production"], "staging": env}
	declared.Spec.Defaults.LANBindAddress = "127.0.0.1"
	// The run's bind mounts must remain writable and removable by the caller.
	if os.Getuid() != 0 {
		declared.Spec.Defaults.RuntimeUID = os.Getuid()
		declared.Spec.Defaults.RuntimeGID = os.Getgid()
	}
	run.leases = map[string]net.Listener{}
	run.report.Ports = map[string]int{}
	type publication struct {
		name string
		port *int
	}
	publications := []publication{{"qbittorrent", &env.Ports.QBittorrent}}
	if !run.options.VPNOnly {
		publications = append(publications, publication{"prowlarr", &env.Ports.Prowlarr},
			publication{"shelfarr", &env.Ports.Shelfarr})
		if run.options.Scenario == "ebook" {
			publications = append(publications, publication{"calibre-web", &env.Ports.CalibreWeb})
		} else {
			publications = append(publications, publication{"audiobookshelf", &env.Ports.Audiobookshelf})
		}
	}
	for _, publication := range publications {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return blocker("LOOPBACK_PORT_UNAVAILABLE", "Make local TCP loopback ports available.")
		}
		*publication.port = listener.Addr().(*net.TCPAddr).Port
		run.leases[publication.name] = listener
		run.report.Ports[publication.name] = *publication.port
	}

	declared.Spec.Environments["staging"] = env
	declared.Spec.Acquisition.PublicTorrentSources = []config.PublicTorrentSource{}
	run.request = NewResolvedPlanRequest(run.options.Root, "staging", declared)
	run.request.runtimeSecrets = filepath.Join(run.working, "secrets")
	for _, directory := range []string{run.request.runtimeSecrets, env.BackupRoot} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			return blocker("WORK_ROOT_UNAVAILABLE", "Check write access to the rehearsal temporary directory.")
		}
	}
	if !run.options.VPNOnly {
		if err := provisionDataLayout(env.DataRoot, declared.Spec.Defaults.RuntimeUID, declared.Spec.Defaults.RuntimeGID); err != nil {
			return blocker("DATA_LAYOUT_UNAVAILABLE", "Use a Docker-shared run filesystem where the rehearsal can create audiobook storage.")
		}
	}
	pins, err := os.ReadFile(run.request.versionsPath)
	if err != nil {
		return blocker("PINS_UNAVAILABLE", "Use a checkout containing the Media Stack versions document.")
	}
	run.report.PinsDigest = checksum(pins)
	run.request.versionsPath = filepath.Join(run.working, "versions.yaml")
	if err := os.WriteFile(run.request.versionsPath, pins, 0o600); err != nil {
		return blocker("PINS_UNAVAILABLE", "Check write access to the private run directory.")
	}
	base, err := (localEngine{}).Plan(ctx, run.request)
	if err != nil {
		return blocker("PLAN_INVALID", "Check the selected Staging declarations and checkout's immutable image pins.")
	}
	var spec rehearsalCompose
	if err := yaml.Unmarshal(base.Compose(), &spec); err != nil {
		return blocker("PLAN_INVALID", "Check the rendered Media Stack Compose plan.")
	}
	services := []string{"gluetun"}
	if !run.options.VPNOnly {
		services = append(services, run.scenario.services()...)
	}
	for name := range spec.Services {
		keep := false
		for _, selected := range services {
			keep = keep || name == selected
		}
		if !keep {
			delete(spec.Services, name)
		}
	}
	if !run.options.VPNOnly {
		if err := run.scenario.configure(run, spec.Services, spec.Configs); err != nil {
			return err
		}
	}
	// The scenario maps the rendered policy into the private run directory.
	spec.Configs = nil
	run.report.Images = map[string]string{}
	labels := map[string]string{rehearsalLabel: run.owner.RunID}
	usedVolumes := map[string]bool{}
	for name, service := range spec.Services {
		image, _ := service["image"].(string)
		if config.ValidateImage(name, image) != nil {
			return blocker("IMAGE_PIN_INVALID", "Use an immutable image digest for each rehearsal service.")
		}
		run.report.Images[name] = image
		service["labels"] = labels
		service["restart"] = "no"
		if mounts, ok := service["volumes"].([]any); ok {
			for _, mount := range mounts {
				if entry, ok := mount.(string); ok {
					usedVolumes[strings.SplitN(entry, ":", 2)[0]] = true
				}
			}
		}
	}
	for name := range spec.Volumes {
		if usedVolumes[name] {
			spec.Volumes[name] = map[string]any{"labels": labels}
		} else {
			delete(spec.Volumes, name)
		}
	}
	for name := range spec.Networks {
		spec.Networks[name] = map[string]any{"labels": labels}
	}
	compose, err := yaml.Marshal(spec)
	if err != nil {
		return blocker("PLAN_INVALID", "Check the disposable Compose plan.")
	}
	run.plan = Plan{compose: compose, rehearsal: &run.owner}
	if _, err := runDockerCompose(ctx, run.plan, "config", "--quiet"); err != nil {
		return blocker("PLAN_COMPOSE_INVALID", "Check Compose support and the disposable plan inputs.")
	}
	run.report.PlanDigest = checksum(compose)
	if err := os.WriteFile(filepath.Join(run.directory, "compose.yaml"), compose, 0o600); err != nil {
		return blocker("EVIDENCE_WRITE_FAILED", "Check write access to the rehearsal evidence directory.")
	}
	run.report.Evidence = append(run.report.Evidence, "compose.yaml")
	return nil
}
