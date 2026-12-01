package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const schemaVersion = "homelab.media-stack/v1alpha1"

type MediaStack struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Spec       MediaStackSpec `yaml:"spec"`
}

type MediaStackSpec struct {
	Defaults     Defaults               `yaml:"defaults"`
	Environments map[string]Environment `yaml:"environments"`
	Acquisition  Acquisition            `yaml:"acquisition,omitempty"`
}

type Defaults struct {
	JellyfinRecoveryScanTime string          `yaml:"jellyfinRecoveryScanTime,omitempty"`
	Timezone                 string          `yaml:"timezone"`
	RuntimeUID               int             `yaml:"runtimeUID"`
	RuntimeGID               int             `yaml:"runtimeGID"`
	LANBindAddress           string          `yaml:"lanBindAddress"`
	BackupRetention          BackupRetention `yaml:"backupRetention"`
}

type BackupRetention struct {
	Daily   int `yaml:"daily"`
	Weekly  int `yaml:"weekly"`
	Monthly int `yaml:"monthly"`
}

// HardwareTranscodingPreference controls whether an Environment detects a hardware overlay.
type HardwareTranscodingPreference string

const (
	HardwareTranscodingAuto     HardwareTranscodingPreference = "auto"
	HardwareTranscodingDisabled HardwareTranscodingPreference = "disabled"
)

// Valid reports whether the preference is part of the declared configuration contract.
func (preference HardwareTranscodingPreference) Valid() bool {
	return preference == HardwareTranscodingAuto || preference == HardwareTranscodingDisabled
}

type Environment struct {
	// SecretScope and RuntimeScope are resolved by Site Inventory, never read from YAML.
	SecretScope         *SecretScope                  `yaml:"-"`
	RuntimeScope        string                        `yaml:"-"`
	VPNSecretsFile      string                        `yaml:"-"`
	ProjectName         string                        `yaml:"projectName"`
	DataRoot            string                        `yaml:"dataRoot"`
	SecretsFile         string                        `yaml:"secretsFile"`
	BackupRoot          string                        `yaml:"backupRoot,omitempty"`
	HardwareTranscoding HardwareTranscodingPreference `yaml:"hardwareTranscoding"`
	FlareSolverrEnabled bool                          `yaml:"flaresolverrEnabled,omitempty"`
	SeriesAutomation    *SeriesAutomation             `yaml:"seriesAutomation,omitempty"`
	Ports               Ports                         `yaml:"ports"`
}

const (
	FlareSolverrService = "flaresolverr"
	FlareSolverrPort    = "8191"
)

// SecretScope identifies the owner of application credentials independently of placement.
type SecretScope struct {
	Site        string `yaml:"site" json:"site"`
	Instance    string `yaml:"instance" json:"instance"`
	Environment string `yaml:"environment" json:"environment"`
}

type Acquisition struct {
	VPN                  VPN                   `yaml:"vpn"`
	PublicTorrentSources []PublicTorrentSource `yaml:"publicTorrentSources"`
}

type PublicTorrentSource struct {
	ID      string `yaml:"id"`
	Enabled bool   `yaml:"enabled"`
}

// ApprovedPublicTorrentSources preserves Internet Archive for older inventories
// that omit the catalog while respecting an explicitly empty or disabled catalog.
func ApprovedPublicTorrentSources(sources []PublicTorrentSource) []string {
	if sources == nil {
		return []string{"internetarchive"}
	}
	var approved []string
	for _, source := range sources {
		if source.Enabled {
			approved = append(approved, source.ID)
		}
	}
	return approved
}

type VPN struct {
	Provider                string `yaml:"provider"`
	Protocol                string `yaml:"protocol"`
	OpenVPNProtocol         string `yaml:"openvpnProtocol"`
	Server                  Server `yaml:"server"`
	CatalogueUpdateInterval string `yaml:"catalogueUpdateInterval"`
}

type Server struct {
	Countries  []string `yaml:"countries"`
	Categories []string `yaml:"categories,omitempty"`
}

type Ports struct {
	Shelfarr       int `yaml:"shelfarr,omitempty"`
	CalibreWeb     int `yaml:"calibre-web,omitempty"`
	Audiobookshelf int `yaml:"audiobookshelf,omitempty"`
	QBittorrent    int `yaml:"qbittorrent"`
	Prowlarr       int `yaml:"prowlarr"`
	Sonarr         int `yaml:"sonarr"`
	Radarr         int `yaml:"radarr"`
	Profilarr      int `yaml:"profilarr"`
	Jellyfin       int `yaml:"jellyfin"`
	Seerr          int `yaml:"seerr"`
	Houndarr       int `yaml:"houndarr"`
	Cleanuparr     int `yaml:"cleanuparr"`
}

type PublishedPort struct {
	Service string
	Port    int
}

func (env Environment) PublishedPorts() []PublishedPort {
	p := env.Ports
	ports := []PublishedPort{{"qbittorrent", p.QBittorrent}, {"prowlarr", p.Prowlarr}, {"sonarr", p.Sonarr}, {"radarr", p.Radarr}, {"profilarr", p.Profilarr}, {"jellyfin", p.Jellyfin}, {"seerr", p.Seerr}, {"audiobookshelf", p.Audiobookshelf}, {"calibre-web", p.CalibreWeb}, {"shelfarr", p.Shelfarr}}
	if env.SeriesAutomation != nil {
		ports = append(ports, PublishedPort{"houndarr", p.Houndarr}, PublishedPort{"cleanuparr", p.Cleanuparr})
	}
	return ports
}

func validatePortIsolation(environments map[string]Environment) error {
	type publication struct {
		PublishedPort
		environment string
	}
	var publications []publication
	for _, name := range []string{"production", "staging"} {
		for _, port := range environments[name].PublishedPorts() {
			if port.Port > 0 {
				publications = append(publications, publication{port, name})
			}
		}
	}
	for i, left := range publications {
		for _, right := range publications[i+1:] {
			if left.Port != right.Port {
				continue
			}
			if IsSeriesCompanion(left.Service) || IsSeriesCompanion(right.Service) {
				return fmt.Errorf("companion port collision between %s/%s and %s/%s", left.environment, left.Service, right.environment, right.Service)
			}
			if left.Service == "shelfarr" || right.Service == "shelfarr" || left.Service == "calibre-web" || right.Service == "calibre-web" || left.Service == "audiobookshelf" || right.Service == "audiobookshelf" {
				return fmt.Errorf("port collision between %s/%s and %s/%s", left.environment, left.Service, right.environment, right.Service)
			}
		}
	}
	return nil
}

type Versions struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	Images     map[string]string `yaml:"images"`
	Policy     Policy            `yaml:"policy"`
}

type Policy struct {
	ProfilarrPCDRevision string `yaml:"profilarrPcdRevision"`
}

var composeProjectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

var digestReference = regexp.MustCompile(`^[^[:space:]@]+@sha256:[a-f0-9]{64}$`)

func Load(path string) (MediaStack, error) {
	var declared MediaStack
	if err := decodeStrict(path, &declared); err != nil {
		return MediaStack{}, fmt.Errorf("load Declared Configuration: %w", err)
	}
	if declared.APIVersion != schemaVersion || declared.Kind != "MediaStack" {
		return MediaStack{}, fmt.Errorf("load Declared Configuration: unsupported document %q %q", declared.APIVersion, declared.Kind)
	}
	seenSources := map[string]bool{}
	for _, source := range declared.Spec.Acquisition.PublicTorrentSources {
		if source.ID != "internetarchive" {
			return MediaStack{}, fmt.Errorf("load Declared Configuration: Public Torrent Source %q is not in the approved catalog", source.ID)
		}
		if seenSources[source.ID] {
			return MediaStack{}, fmt.Errorf("load Declared Configuration: Public Torrent Source %q is declared more than once", source.ID)
		}
		seenSources[source.ID] = true
	}
	ApplyPortDefaults(declared.Spec.Environments)
	return declared, nil
}

// ApplyPortDefaults resolves ports introduced after the original inventory schema.
func ApplyPortDefaults(environments map[string]Environment) {
	for name, env := range environments {
		if env.Ports.Audiobookshelf == 0 {
			env.Ports.Audiobookshelf = 13378
			if name == "staging" {
				env.Ports.Audiobookshelf = 23378
			}
		}
		if env.Ports.Shelfarr == 0 {
			env.Ports.Shelfarr = 5056
			if name == "staging" {
				env.Ports.Shelfarr = 15056
			}
		}
		if env.Ports.CalibreWeb == 0 {
			env.Ports.CalibreWeb = 8083
			if name == "staging" {
				env.Ports.CalibreWeb = 18083
			}
		}
		environments[name] = env
	}
}

func Write(path string, declared MediaStack) error {
	if declared.Spec.Acquisition.PublicTorrentSources == nil {
		declared.Spec.Acquisition.PublicTorrentSources = []PublicTorrentSource{{ID: "internetarchive", Enabled: true}}
	}
	contents, err := yaml.Marshal(declared)
	if err != nil {
		return fmt.Errorf("encode Declared Configuration: %w", err)
	}
	return writeAtomic(path, contents, 0o644)
}

func (declared MediaStack) ValidateEnvironment(name string) error {
	return declared.validateEnvironment(name, false)
}

func (declared MediaStack) ValidateInitializableEnvironment(name string) error {
	return declared.validateEnvironment(name, true)
}

func (declared MediaStack) validateEnvironment(name string, allowMissingHardwarePreference bool) error {
	if name != "production" && name != "staging" {
		return fmt.Errorf("environment %q is not production or staging", name)
	}
	if _, exists := declared.Spec.Environments[name]; !exists {
		return fmt.Errorf("environment %q is not declared", name)
	}
	if _, err := declared.Spec.Defaults.JellyfinRecoveryScanMinutes(name); err != nil {
		return err
	}
	for environmentName, environment := range declared.Spec.Environments {
		if p := environment.Ports.Shelfarr; p < 0 || p > 65535 {
			return fmt.Errorf("environment %s shelfarr port must be 1..65535", environmentName)
		}
		if p := environment.Ports.CalibreWeb; p < 0 || p > 65535 {
			return fmt.Errorf("environment %s calibre-web port must be 1..65535", environmentName)
		}
		if environment.ProjectName != "" && !composeProjectName.MatchString(environment.ProjectName) {
			return fmt.Errorf("environment %s requires a valid Compose project name", environmentName)
		}
		if environment.Ports.Audiobookshelf < 0 || environment.Ports.Audiobookshelf > 65535 {
			return fmt.Errorf("environment %s audiobookshelf port must be a TCP port", environmentName)
		}
		if environment.SeriesAutomation != nil {
			if err := environment.SeriesAutomation.Validate(); err != nil {
				return fmt.Errorf("environment %s: %w", environmentName, err)
			}
			if environment.Ports.Houndarr < 1 || environment.Ports.Houndarr > 65535 || environment.Ports.Cleanuparr < 1 || environment.Ports.Cleanuparr > 65535 || environment.Ports.Houndarr == environment.Ports.Cleanuparr {
				return fmt.Errorf("environment %s companion ports must be distinct TCP ports", environmentName)
			}
		}
	}
	if err := validatePortIsolation(declared.Spec.Environments); err != nil {
		return err
	}
	preference := declared.Spec.Environments[name].HardwareTranscoding
	if !preference.Valid() && !(allowMissingHardwarePreference && preference == "") {
		return fmt.Errorf("environment %q hardwareTranscoding must be auto or disabled", name)
	}
	production, productionExists := declared.Spec.Environments["production"]
	staging, stagingExists := declared.Spec.Environments["staging"]
	if !productionExists || !stagingExists {
		return fmt.Errorf("Production and Staging Environments must both be declared")
	}
	if production.ProjectName == "" || staging.ProjectName == "" || production.ProjectName == staging.ProjectName || production.SecretsFile == "" || staging.SecretsFile == "" || filepath.Clean(production.SecretsFile) == filepath.Clean(staging.SecretsFile) {
		return fmt.Errorf("Production and Staging application state requires distinct project names and secret documents")
	}
	if !filepath.IsAbs(production.DataRoot) || !filepath.IsAbs(staging.DataRoot) {
		return fmt.Errorf("Production and Staging data roots must be absolute")
	}
	productionRoot := filepath.Clean(production.DataRoot)
	stagingRoot := filepath.Clean(staging.DataRoot)
	if pathContains(productionRoot, stagingRoot) || pathContains(stagingRoot, productionRoot) {
		return fmt.Errorf("Production and Staging data roots must not overlap: %q and %q", productionRoot, stagingRoot)
	}
	return nil
}

func (declared MediaStack) ValidateBackupEnvironment(name string) error {
	if err := declared.ValidateEnvironment(name); err != nil {
		return err
	}
	retention := declared.Spec.Defaults.BackupRetention
	if retention.Daily < 0 || retention.Weekly < 0 || retention.Monthly < 0 {
		return fmt.Errorf("backup retention counts must not be negative")
	}
	if retention.Daily+retention.Weekly+retention.Monthly == 0 {
		return fmt.Errorf("backup retention must keep at least one daily, weekly, or monthly archive")
	}
	production := declared.Spec.Environments["production"]
	staging := declared.Spec.Environments["staging"]
	if !filepath.IsAbs(production.BackupRoot) || !filepath.IsAbs(staging.BackupRoot) {
		return fmt.Errorf("Production and Staging backup roots must be absolute")
	}
	productionRoot := filepath.Clean(production.BackupRoot)
	stagingRoot := filepath.Clean(staging.BackupRoot)
	if pathContains(productionRoot, stagingRoot) || pathContains(stagingRoot, productionRoot) {
		return fmt.Errorf("Production and Staging backup roots must not overlap: %q and %q", productionRoot, stagingRoot)
	}
	dataRoots := []string{filepath.Clean(production.DataRoot), filepath.Clean(staging.DataRoot)}
	backupRoots := []string{productionRoot, stagingRoot}
	for _, dataRoot := range dataRoots {
		for _, backupRoot := range backupRoots {
			if pathsOverlap(dataRoot, backupRoot) {
				return fmt.Errorf("backup roots must not overlap Production or Staging data roots: %q and %q", backupRoot, dataRoot)
			}
		}
	}
	return nil
}

func pathContains(parent, candidate string) bool {
	relative, err := filepath.Rel(parent, candidate)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func pathsOverlap(first, second string) bool {
	return pathContains(first, second) || pathContains(second, first)
}

func LoadVersions(path string) (Versions, error) {
	var versions Versions
	if err := decodeStrict(path, &versions); err != nil {
		return Versions{}, fmt.Errorf("load checked-in versions: %w", err)
	}
	if versions.APIVersion != schemaVersion || versions.Kind != "MediaStackVersions" {
		return Versions{}, fmt.Errorf("load checked-in versions: unsupported document %q %q", versions.APIVersion, versions.Kind)
	}
	return versions, nil
}

func ValidateImage(name, reference string) error {
	if !digestReference.MatchString(reference) {
		return fmt.Errorf("image %q must be an immutable sha256 digest reference", name)
	}
	return nil
}

func decodeStrict(path string, destination any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	return decoder.Decode(destination)
}

func writeAtomic(path string, contents []byte, fallbackMode os.FileMode) error {
	mode := fallbackMode
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".media-stack-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(contents); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}
