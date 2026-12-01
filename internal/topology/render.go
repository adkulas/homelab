package topology

import (
	_ "embed"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/adkulas/homelab/internal/config"
	"github.com/adkulas/homelab/internal/hardware"
	"github.com/adkulas/homelab/internal/qbittorrent"
	"github.com/adkulas/homelab/services/media"
	"gopkg.in/yaml.v3"
)

type runtimeIdentity uint8

const (
	inheritedIdentity runtimeIdentity = iota
	puidIdentity
	composeUserIdentity
)

type serviceDefinition struct {
	name         string
	identity     runtimeIdentity
	configTarget string
	port         func(config.Ports) int
	targetPort   int
	dataMount    func(string) string
}

//go:embed shelfarr_policy.rb
var shelfarrPolicy string

const (
	FlareSolverrOwnerLabel     = "io.homelab.media-stack.flaresolverr"
	FlareSolverrStartupSeconds = "120"
	flareSolverrHealthEndpoint = "http://127.0.0.1:" + config.FlareSolverrPort + "/health"
	flareSolverrHealthInterval = "2s"
	flareSolverrHealthTimeout  = "3s"
	flareSolverrHealthRetries  = 50
)

var serviceDefinitions = []serviceDefinition{
	{name: "shelfarr", identity: puidIdentity, configTarget: "/rails/storage", port: func(ports config.Ports) int { return ports.Shelfarr }, targetPort: 80},
	{name: "calibre-web", identity: puidIdentity, configTarget: "/config", port: func(ports config.Ports) int { return ports.CalibreWeb }, targetPort: 8083},
	{name: "gluetun", identity: inheritedIdentity, configTarget: "/gluetun", port: func(ports config.Ports) int { return ports.QBittorrent }, targetPort: 8080},
	{name: "qbittorrent", identity: puidIdentity, configTarget: "/config", dataMount: func(root string) string { return path.Join(root, "torrents") + ":/data/torrents" }},
	{name: "prowlarr", identity: puidIdentity, configTarget: "/config", port: func(ports config.Ports) int { return ports.Prowlarr }, targetPort: 9696},
	{name: config.FlareSolverrService},
	{name: "sonarr", identity: puidIdentity, configTarget: "/config", port: func(ports config.Ports) int { return ports.Sonarr }, targetPort: 8989, dataMount: func(root string) string { return root + ":/data" }},
	{name: "radarr", identity: puidIdentity, configTarget: "/config", port: func(ports config.Ports) int { return ports.Radarr }, targetPort: 7878, dataMount: func(root string) string { return root + ":/data" }},
	{name: "profilarr", identity: puidIdentity, configTarget: "/config", port: func(ports config.Ports) int { return ports.Profilarr }, targetPort: 6868},
	{name: "jellyfin", identity: composeUserIdentity, configTarget: "/config", port: func(ports config.Ports) int { return ports.Jellyfin }, targetPort: 8096, dataMount: func(root string) string { return path.Join(root, "media") + ":/data/media:ro" }},
	{name: "houndarr", identity: puidIdentity, configTarget: "/data", port: func(ports config.Ports) int { return ports.Houndarr }, targetPort: 8877},
	{name: "cleanuparr", identity: puidIdentity, configTarget: "/config", port: func(ports config.Ports) int { return ports.Cleanuparr }, targetPort: 11011},
	{name: "audiobookshelf", configTarget: "/config", port: func(ports config.Ports) int { return ports.Audiobookshelf }, targetPort: 80, dataMount: func(root string) string { return path.Join(root, "books", "audiobooks") + ":/audiobooks:ro" }},
	{name: "seerr", identity: composeUserIdentity, configTarget: "/app/config", port: func(ports config.Ports) int { return ports.Seerr }, targetPort: 5055},
}

type composeProject struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
	Networks map[string]composeNetwork `yaml:"networks"`
	Secrets  map[string]composeSecret  `yaml:"secrets"`
	Configs  map[string]composeConfig  `yaml:"configs,omitempty"`
	Volumes  map[string]composeVolume  `yaml:"volumes"`
}

type composeConfig struct {
	Content string `yaml:"content"`
}

type composeConfigMount struct {
	Source string `yaml:"source"`
	Target string `yaml:"target"`
}

type composeService struct {
	Configs     []composeConfigMount             `yaml:"configs,omitempty"`
	Tmpfs       []string                         `yaml:"tmpfs,omitempty"`
	Entrypoint  []string                         `yaml:"entrypoint,omitempty"`
	Image       string                           `yaml:"image"`
	User        string                           `yaml:"user,omitempty"`
	Environment map[string]string                `yaml:"environment"`
	EnvFile     []composeEnvFile                 `yaml:"env_file,omitempty"`
	CapAdd      []string                         `yaml:"cap_add,omitempty"`
	Devices     []string                         `yaml:"devices,omitempty"`
	GroupAdd    []string                         `yaml:"group_add,omitempty"`
	Restart     string                           `yaml:"restart"`
	Labels      map[string]string                `yaml:"labels,omitempty"`
	Healthcheck *composeHealthcheck              `yaml:"healthcheck,omitempty"`
	Logging     composeLogging                   `yaml:"logging"`
	NetworkMode string                           `yaml:"network_mode,omitempty"`
	Networks    map[string]composeServiceNetwork `yaml:"networks,omitempty"`
	DependsOn   map[string]composeDependency     `yaml:"depends_on,omitempty"`
	Ports       []string                         `yaml:"ports,omitempty"`
	Secrets     []string                         `yaml:"secrets,omitempty"`
	Volumes     []string                         `yaml:"volumes"`
}

type composeHealthcheck struct {
	Test     []string `yaml:"test"`
	Interval string   `yaml:"interval"`
	Timeout  string   `yaml:"timeout"`
	Retries  int      `yaml:"retries"`
}

type composeServiceNetwork struct {
	Aliases []string `yaml:"aliases,omitempty"`
}

type composeDependency struct {
	Condition string `yaml:"condition"`
}

type composeEnvFile struct {
	Path     string `yaml:"path"`
	Required bool   `yaml:"required"`
}

type composeLogging struct {
	Driver  string            `yaml:"driver"`
	Options map[string]string `yaml:"options"`
}

type composeVolume struct{}
type composeNetwork struct{}
type composeSecret struct {
	File string `yaml:"file"`
}

func Render(defaults config.Defaults, environment config.Environment, vpn config.VPN, images map[string]string, runtimeSecretDirectory string, transcoding hardware.Transcoding, bootRecovery bool, sources ...config.PublicTorrentSource) ([]byte, error) {
	if defaults.Timezone == "" {
		return nil, fmt.Errorf("declared timezone is required")
	}
	if defaults.RuntimeUID <= 0 || defaults.RuntimeGID <= 0 {
		return nil, fmt.Errorf("declared runtime UID and GID must be non-root numeric IDs")
	}

	project := composeProject{
		Name:     environment.ProjectName,
		Services: make(map[string]composeService, len(serviceDefinitions)),
		Networks: map[string]composeNetwork{"application": {}},
		Secrets: map[string]composeSecret{
			"openvpn_user":     {File: filepath.Join(runtimeSecretDirectory, "openvpn_user")},
			"openvpn_password": {File: filepath.Join(runtimeSecretDirectory, "openvpn_password")},
		},
		Configs: make(map[string]composeConfig),
		Volumes: make(map[string]composeVolume, len(serviceDefinitions)),
	}
	for _, definition := range serviceDefinitions {
		if config.IsSeriesCompanion(definition.name) && environment.SeriesAutomation == nil {
			continue
		}
		if definition.name == config.FlareSolverrService && !environment.FlareSolverrEnabled {
			continue
		}
		reference, exists := images[definition.name]
		if !exists {
			return nil, fmt.Errorf("checked-in versions do not declare image %q", definition.name)
		}
		if err := config.ValidateImage(definition.name, reference); err != nil {
			return nil, err
		}

		serviceEnvironment := map[string]string{"TZ": defaults.Timezone}
		user := ""
		switch definition.identity {
		case puidIdentity:
			serviceEnvironment["PUID"] = strconv.Itoa(defaults.RuntimeUID)
			serviceEnvironment["PGID"] = strconv.Itoa(defaults.RuntimeGID)
		case composeUserIdentity:
			user = fmt.Sprintf("%d:%d", defaults.RuntimeUID, defaults.RuntimeGID)
		}
		volumeName := definition.name + "-config"
		var mounts []string
		if definition.configTarget != "" {
			mounts = append(mounts, volumeName+":"+definition.configTarget)
			project.Volumes[volumeName] = composeVolume{}
		}
		if definition.name == "audiobookshelf" {
			mounts = append(mounts, "audiobookshelf-metadata:/metadata")
			project.Volumes["audiobookshelf-metadata"] = composeVolume{}
		}
		if definition.dataMount != nil {
			mounts = append(mounts, definition.dataMount(environment.DataRoot))
		}
		var ports []string
		if definition.port != nil {
			targetPort := definition.targetPort
			if definition.name == "gluetun" {
				targetPort = environment.Ports.QBittorrent
			}
			bindAddress := defaults.LANBindAddress
			if config.IsSeriesCompanion(definition.name) {
				bindAddress = "127.0.0.1"
			}
			ports = []string{fmt.Sprintf("%s:%d:%d", bindAddress, definition.port(environment.Ports), targetPort)}
		}
		var secrets []string
		var envFiles []composeEnvFile
		var capabilities []string
		var devices []string
		var groups []string
		networkMode := ""
		networks := map[string]composeServiceNetwork{"application": {}}
		var dependsOn map[string]composeDependency
		if definition.name == "gluetun" {
			serviceEnvironment["VPN_SERVICE_PROVIDER"] = vpn.Provider
			serviceEnvironment["VPN_TYPE"] = vpn.Protocol
			serviceEnvironment["OPENVPN_PROTOCOL"] = vpn.OpenVPNProtocol
			serviceEnvironment["SERVER_COUNTRIES"] = strings.Join(vpn.Server.Countries, ",")
			if len(vpn.Server.Categories) > 0 {
				serviceEnvironment["SERVER_CATEGORIES"] = strings.Join(vpn.Server.Categories, ",")
			}
			serviceEnvironment["UPDATER_PERIOD"] = vpn.CatalogueUpdateInterval
			serviceEnvironment["FIREWALL"] = "on"
			serviceEnvironment["FIREWALL_INPUT_PORTS"] = strconv.Itoa(environment.Ports.QBittorrent)
			serviceEnvironment["VPN_PORT_FORWARDING"] = "off"
			serviceEnvironment["OPENVPN_USER_SECRETFILE"] = "/run/secrets/openvpn_user"
			serviceEnvironment["OPENVPN_PASSWORD_SECRETFILE"] = "/run/secrets/openvpn_password"
			secrets = []string{"openvpn_user", "openvpn_password"}
			capabilities = []string{"NET_ADMIN"}
			devices = []string{"/dev/net/tun:/dev/net/tun"}
			networks["application"] = composeServiceNetwork{Aliases: []string{"qbittorrent"}}
		}
		if definition.name == "qbittorrent" {
			serviceEnvironment["WEBUI_PORT"] = strconv.Itoa(environment.Ports.QBittorrent)
			networkMode = "service:gluetun"
			networks = nil
			dependsOn = map[string]composeDependency{"gluetun": {Condition: "service_healthy"}}
		}
		var configs []composeConfigMount
		var entrypoint []string
		if definition.name == "calibre-web" {
			ebooks := path.Join(environment.DataRoot, "books/ebooks")
			mounts = append(mounts,
				path.Join(environment.DataRoot, "books/calibre")+":/calibre-library",
				path.Join(ebooks, "inbox")+":/cwa-book-ingest",
				ebooks+":/media-stack/ebooks",
				path.Join(ebooks, "ready")+":/media-stack/ebooks/ready:ro",
			)
			project.Configs["ebook-intake"] = composeConfig{Content: media.ImportEbook}
			project.Configs["ebook-calibredb"] = composeConfig{Content: media.EbookCalibreDB}
			project.Configs["ebook-intake-init"] = composeConfig{Content: strings.ReplaceAll(media.EbookIntakeInit, "$", "$$")}
			configs = []composeConfigMount{
				{Source: "ebook-intake", Target: "/media-stack/import-ebook"},
				{Source: "ebook-calibredb", Target: "/media-stack/ebook-calibredb"},
				{Source: "ebook-intake-init", Target: "/media-stack/ebook-intake-init"},
			}
			entrypoint = []string{"/bin/sh", "/media-stack/ebook-intake-init"}
		}
		if definition.name == "shelfarr" {
			serviceEnvironment["SOLID_QUEUE_IN_PUMA"] = "1"
			serviceEnvironment["MEDIA_STACK_BOOK_CLIENT_URL"] = qbittorrent.InternalURL(environment.Ports.QBittorrent)
			serviceEnvironment["MEDIA_STACK_APPROVED_BOOK_SOURCES"] = strings.Join(config.ApprovedPublicTorrentSources(sources), ",")
			project.Configs["shelfarr-book-policy"] = composeConfig{Content: shelfarrPolicy}
			configs = []composeConfigMount{{Source: "shelfarr-book-policy", Target: "/rails/config/initializers/media_stack_book_policy.rb"}}
			mounts = append(mounts, environment.DataRoot+":/data")
		}
		if definition.name == "profilarr" {
			envFiles = []composeEnvFile{{Path: filepath.Join(runtimeSecretDirectory, "profilarr.env"), Required: false}}
		}
		if definition.name == "jellyfin" && transcoding.Status == hardware.TranscodingSupported {
			devices = []string{transcoding.RenderDevice + ":" + transcoding.RenderDevice}
			groups = []string{strconv.Itoa(transcoding.GroupID)}
		}
		restart := "unless-stopped"
		if bootRecovery && (definition.name == "gluetun" || definition.name == "qbittorrent") {
			restart = "on-failure"
		}
		var maskedPaths []string
		if definition.name == "calibre-web" {
			// The pinned watcher can leave an in-flight marker after a crash.
			// A fresh container start must reconsider the copy still in inbox.
			maskedPaths = []string{fmt.Sprintf("/tmp/cwa_ingest_processing:rw,noexec,nosuid,nodev,mode=0750,uid=%d,gid=%d",
				defaults.RuntimeUID, defaults.RuntimeGID)}
		}
		if definition.name == "shelfarr" {
			maskedPaths = []string{
				"/data/media:ro,noexec,nosuid,nodev",
				"/data/torrents/movies:ro,noexec,nosuid,nodev",
				"/data/torrents/series:ro,noexec,nosuid,nodev",
				"/data/books/calibre:ro,noexec,nosuid,nodev",
				"/data/books/ebooks/inbox:ro,noexec,nosuid,nodev",
				"/data/books/ebooks/.intake:ro,noexec,nosuid,nodev",
			}
		}
		if definition.name == "sonarr" || definition.name == "radarr" {
			maskedPaths = []string{"/data/books:ro,noexec,nosuid,nodev"}
		}
		service := composeService{
			Configs:     configs,
			Entrypoint:  entrypoint,
			Tmpfs:       maskedPaths,
			Image:       reference,
			User:        user,
			Environment: serviceEnvironment,
			EnvFile:     envFiles,
			CapAdd:      capabilities,
			Devices:     devices,
			GroupAdd:    groups,
			Restart:     restart,
			Logging: composeLogging{
				Driver: "json-file",
				Options: map[string]string{
					"max-size": "10m",
					"max-file": "3",
				},
			},
			NetworkMode: networkMode,
			Networks:    networks,
			DependsOn:   dependsOn,
			Ports:       ports,
			Secrets:     secrets,
			Volumes:     mounts,
		}
		if definition.name == config.FlareSolverrService {
			service.Labels = map[string]string{FlareSolverrOwnerLabel: "true"}
			service.Healthcheck = &composeHealthcheck{
				Test:     []string{"CMD", "curl", "--fail", "--silent", flareSolverrHealthEndpoint},
				Interval: flareSolverrHealthInterval, Timeout: flareSolverrHealthTimeout, Retries: flareSolverrHealthRetries,
			}
		}
		project.Services[definition.name] = service
	}
	return yaml.Marshal(project)
}

const (
	AudiobookshelfSetupNetwork = "audiobookshelf-setup"
	ShelfarrSetupNetwork       = "shelfarr-setup"
)

func AudiobookshelfSetup(compose []byte) ([]byte, error) {
	return loopbackSetup(compose, "audiobookshelf", AudiobookshelfSetupNetwork)
}

func ShelfarrSetup(compose []byte) ([]byte, error) {
	return loopbackSetup(compose, "shelfarr", ShelfarrSetupNetwork)
}

// loopbackSetup keeps the unauthenticated first-run endpoint on a temporary
// loopback port while reusing the project and application volumes.
func loopbackSetup(compose []byte, name, network string) ([]byte, error) {
	var project composeProject
	if err := yaml.Unmarshal(compose, &project); err != nil {
		return nil, err
	}
	service := project.Services[name]
	project.Networks[network] = composeNetwork{}
	service.Networks = map[string]composeServiceNetwork{network: {}}
	service.Ports = []string{"127.0.0.1::80"}
	project.Services[name] = service
	return yaml.Marshal(project)
}
