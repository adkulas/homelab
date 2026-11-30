package acceptance_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/adkulas/homelab/internal/config"
	"github.com/adkulas/homelab/internal/engine"
	"github.com/adkulas/homelab/internal/jellyfin"
)

var bookRecoveryVolumes = []string{"shelfarr-config", "audiobookshelf-config", "audiobookshelf-metadata", "calibre-web-config"}

func TestDisposableStagingRestoreDrillRestoresProductionBackupSafely(t *testing.T) {
	if os.Getenv("MEDIA_STACK_LIVE_RESTORE_DRILL") != "1" {
		t.Skip("set MEDIA_STACK_LIVE_RESTORE_DRILL=1 to run the full disposable Restore Drill acceptance test")
	}
	repository := repositoryRoot(t)
	versions, err := config.LoadVersions(filepath.Join(repository, "services", "media", "versions.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	jellyfinImage := versions.Images["jellyfin"]
	temporary := t.TempDir()
	productionProject := fmt.Sprintf("media-production-drill-%d", os.Getpid())
	stagingProject := fmt.Sprintf("media-staging-drill-%d", os.Getpid())
	for _, project := range []string{productionProject, stagingProject} {
		t.Cleanup(func() {
			label := "label=com.docker.compose.project=" + project
			output, _ := exec.Command("docker", "ps", "-aq", "--filter", label).Output()
			for _, container := range strings.Fields(string(output)) {
				_ = exec.Command("docker", "rm", "--force", container).Run()
			}
			output, _ = exec.Command("docker", "network", "ls", "-q", "--filter", label).Output()
			for _, network := range strings.Fields(string(output)) {
				_ = exec.Command("docker", "network", "rm", network).Run()
			}
			for _, volume := range backupFixtureVolumes {
				_ = exec.Command("docker", "volume", "rm", project+"_"+volume).Run()
			}
		})
	}
	configPath := liveRestoreDrillConfig(t, repository, temporary, productionProject, stagingProject)
	productionData := filepath.Join(temporary, "data", "production")
	stagingData := filepath.Join(temporary, "data", "staging")
	for _, root := range []string{productionData, stagingData} {
		for _, relative := range []string{"media/movies", "media/series/The Lucy Show/Season 01", "torrents/movies", "torrents/series"} {
			if err := os.MkdirAll(filepath.Join(root, relative), 0o750); err != nil {
				t.Fatal(err)
			}
		}
	}
	liveCreateMediaFixture(t, jellyfinImage, filepath.Join(productionData, "media", "movies"), "recovered-movie.mp4")
	liveCreateMediaFixture(t, jellyfinImage, filepath.Join(productionData, "media", "series", "The Lucy Show", "Season 01"), "The Lucy Show - S01E01.mp4")
	copyFile(t, filepath.Join(productionData, "media", "movies", "recovered-movie.mp4"), filepath.Join(stagingData, "media", "movies", "recovered-movie.mp4"), 0o600)
	copyFile(t, filepath.Join(productionData, "media", "series", "The Lucy Show", "Season 01", "The Lucy Show - S01E01.mp4"), filepath.Join(stagingData, "media", "series", "The Lucy Show", "Season 01", "The Lucy Show - S01E01.mp4"), 0o600)

	for _, project := range []string{productionProject, stagingProject} {
		for _, service := range backupFixtureVolumes {
			volume := project + "_" + service
			liveDocker(t, "volume", "create", volume)
			liveWriteVolumeFile(t, jellyfinImage, volume, project+"-"+strings.TrimSuffix(service, "-config")+"\n")
		}
	}

	productionJellyfinVolume := productionProject + "_jellyfin-config"
	liveDocker(t, "run", "--rm", "--user", "0:0", "--volume", productionJellyfinVolume+":/config", "--entrypoint", "/bin/sh", jellyfinImage, "-c", "rm -rf /config/* && chown -R "+strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid())+" /config")
	productionPort := liveFreePort(t)
	productionContainer := productionProject + "-bootstrap"
	productionCache := filepath.Join(temporary, "production-cache")
	if err := os.MkdirAll(productionCache, 0o750); err != nil {
		t.Fatal(err)
	}
	liveDocker(t, "run", "--detach", "--rm", "--name", productionContainer,
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--publish", "127.0.0.1:"+strconv.Itoa(productionPort)+":8096",
		"--volume", productionJellyfinVolume+":/config",
		"--volume", productionCache+":/cache",
		"--volume", filepath.Join(productionData, "media")+":/data/media:ro",
		jellyfinImage,
	)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "--force", productionContainer).Run() })
	productionAddress := "http://127.0.0.1:" + strconv.Itoa(productionPort)
	productionClient := jellyfin.New(productionAddress, &http.Client{Timeout: 10 * time.Second})
	productionCredentials := jellyfin.Credentials{Username: "production-household", Password: "production-jellyfin-password"}
	deadline := time.Now().Add(2 * time.Minute)
	pollJellyfin(t, deadline, "initialize Production recovery state", func() (bool, error) {
		return true, productionClient.ReconcileLibraries(context.Background(), productionCredentials)
	})
	scanDisposableJellyfinLibrary(t, productionAddress, productionCredentials)
	deadline = time.Now().Add(2 * time.Minute)
	pollJellyfin(t, deadline, "index the Production movie", func() (bool, error) {
		return productionClient.MoviePlaybackReady(context.Background(), productionCredentials, "/data/media/movies/recovered-movie.mp4")
	})
	pollJellyfin(t, deadline, "index the Production episode", func() (bool, error) {
		return productionClient.EpisodePlaybackReady(context.Background(), productionCredentials, "/data/media/series/The Lucy Show/Season 01/The Lucy Show - S01E01.mp4")
	})
	liveDocker(t, "stop", productionContainer)

	calibreImage := versions.Images["calibre-web"]
	productionLibrary := filepath.Join(productionData, "books/calibre")
	stagingLibrary := filepath.Join(stagingData, "books/calibre")
	const productionTitle = "Production recovery fixture"
	const stagingTitle = "Staging recovery fixture"
	liveCreateCalibreLibrary(t, calibreImage, productionLibrary, productionTitle)
	liveCreateCalibreLibrary(t, calibreImage, stagingLibrary, stagingTitle)

	productionAudiobook := liveCreateAudiobookFixture(t, jellyfinImage, productionData, "440")
	stagingAudiobook := liveCreateAudiobookFixture(t, jellyfinImage, stagingData, "660")
	productionAudio := readFile(t, productionAudiobook)
	stagingAudio := readFile(t, stagingAudiobook)
	if bytes.Equal(productionAudio, stagingAudio) {
		t.Fatal("Production and Staging audiobook inputs must differ")
	}

	productionBackup := liveDrillBackup(t, configPath, "production")
	stagingBackup := liveDrillBackup(t, configPath, "staging")

	credentialsPath, runtimeDirectory, drillEnvironment := liveRestoreDrillCredentials(t, temporary)
	preview := restoreCommand(t, "--environment", "staging", "--config", configPath, "--backup", productionBackup.ManifestPath, "--as-restore-drill", "--credentials", credentialsPath)
	preview.Env = drillEnvironment
	if output, err := preview.CombinedOutput(); err == nil || !strings.Contains(string(output), "restore requires --confirm") {
		t.Fatalf("preview real Restore Drill:\n%s", output)
	}
	restore := restoreCommand(t, "--environment", "staging", "--config", configPath, "--backup", productionBackup.ManifestPath, "--as-restore-drill", "--credentials", credentialsPath, "--confirm", "--output", "json")
	restore.Env = drillEnvironment
	restoreOutput, err := restore.CombinedOutput()
	if err != nil {
		t.Fatalf("execute real Restore Drill: %v\n%s", err, restoreOutput)
	}

	stagingAddress := "http://127.0.0.1:" + strconv.Itoa(liveConfiguredJellyfinPort(t, configPath))
	stagingClient := jellyfin.New(stagingAddress, &http.Client{Timeout: 10 * time.Second})
	drillCredentials := jellyfin.Credentials{Username: "drill-household", Password: "drill-jellyfin-password"}
	scanDisposableJellyfinLibrary(t, stagingAddress, drillCredentials)
	pollJellyfin(t, time.Now().Add(2*time.Minute), "serve recovered movie with rotated credentials", func() (bool, error) {
		return stagingClient.MoviePlaybackReady(context.Background(), drillCredentials, "/data/media/movies/recovered-movie.mp4")
	})
	pollJellyfin(t, time.Now().Add(2*time.Minute), "serve recovered episode with rotated credentials", func() (bool, error) {
		return stagingClient.EpisodePlaybackReady(context.Background(), drillCredentials, "/data/media/series/The Lucy Show/Season 01/The Lucy Show - S01E01.mp4")
	})

	running := strings.Fields(liveDocker(t, "ps", "--filter", "label=com.docker.compose.project="+stagingProject, "--format", "{{.Label \"com.docker.compose.service\"}}"))
	if len(running) != 1 || running[0] != "jellyfin" {
		t.Fatalf("running Staging Restore Drill services = %v, want only jellyfin", running)
	}
	for _, volume := range append([]string{"profilarr-config"}, bookRecoveryVolumes...) {
		want := stagingProject + "-" + strings.TrimSuffix(volume, "-config")
		if got := liveReadVolumeFile(t, jellyfinImage, stagingProject+"_"+volume); got != want {
			t.Errorf("post-drill %s state = %q, want %q", volume, got, want)
		}
	}
	// The drill preserves Staging's entire book library. Recover the Staging
	// storage archive into a fresh directory, then install it as one unit.
	liveCheckCalibreLibrary(t, calibreImage, stagingLibrary, stagingTitle)
	liveRecoverCalibreLibrary(t, stagingBackup, stagingLibrary)
	liveCheckCalibreLibrary(t, calibreImage, stagingLibrary, stagingTitle)
	liveCheckCalibreLibrary(t, calibreImage, productionLibrary, productionTitle)
	if !bytes.Equal(readFile(t, stagingAudiobook), stagingAudio) || !bytes.Equal(readFile(t, productionAudiobook), productionAudio) {
		t.Fatal("isolated audiobook data changed during the Restore Drill")
	}

	if got := liveReadVolumeFile(t, jellyfinImage, stagingProject+"_qbittorrent-config"); got != productionProject+"-qbittorrent" {
		t.Fatalf("recovered qBittorrent state = %q, want Production backup state", got)
	}
	if _, err := os.Stat(filepath.Join(runtimeDirectory, "media-stack", stagingProject, "openvpn_user")); err != nil {
		t.Fatalf("rotated Staging runtime credentials were not materialized: %v", err)
	}
}

func liveDrillBackup(t *testing.T, configPath, environment string) engine.BackupReport {
	t.Helper()
	command := backupCommand(t, "--environment", environment, "--config", configPath, "--protect", "--include-calibre-library", "--output", "json")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("create %s backup: %v\n%s", environment, err, output)
	}
	var report engine.BackupReport
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatalf("decode %s backup report: %v\n%s", environment, err, output)
	}
	if !report.Complete || report.CalibreLibrarySHA256 == "" {
		t.Fatalf("%s backup is missing the complete Calibre library", environment)
	}
	covered := map[string]bool{}
	for _, service := range report.Services {
		covered[service.Volume] = service.DockerVolume == report.ProjectName+"_"+service.Volume
	}
	for _, volume := range bookRecoveryVolumes {
		if !covered[volume] {
			t.Errorf("%s backup is missing %s", environment, volume)
		}
	}
	return report
}

func liveCreateCalibreLibrary(t *testing.T, image, library, title string) {
	t.Helper()
	if err := os.MkdirAll(library, 0750); err != nil {
		t.Fatal(err)
	}
	liveCalibre(t, image, library, "/bin/sh", "-ec", `
			printf 'An original recovery test publication.\n' > /tmp/book.txt
			/app/calibre/ebook-convert /tmp/book.txt /tmp/book.epub --title "$1" >/dev/null
			/app/calibre/ebook-convert /tmp/book.epub /tmp/book.azw3 >/dev/null
			/app/calibre/calibredb add --with-library /library /tmp/book.epub
			/app/calibre/calibredb add_format --with-library /library 1 /tmp/book.azw3
		`, "calibre-fixture", title)
}

func liveCheckCalibreLibrary(t *testing.T, image, library, title string) {
	t.Helper()
	listing := liveCalibre(t, image, library, "/app/calibre/calibredb", "list", "--with-library", "/library", "--fields", "title,formats", "--for-machine")
	var records []struct {
		Title   string   `json:"title"`
		Formats []string `json:"formats"`
	}
	if err := json.Unmarshal([]byte(listing), &records); err != nil {
		t.Fatalf("parse Calibre catalog: %v\n%s", err, listing)
	}
	if len(records) != 1 || records[0].Title != title || len(records[0].Formats) != 2 {
		t.Fatalf("expected EPUB and AZW3 on one Calibre record for %q, got %+v", title, records)
	}
	formats := map[string]bool{}
	for _, format := range records[0].Formats {
		name, ok := strings.CutPrefix(format, "/library/")
		if !ok || !filepath.IsLocal(name) {
			t.Fatalf("unexpected Calibre format path %q", format)
		}
		info, err := os.Stat(filepath.Join(library, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Fatalf("catalog references missing or empty file %q: %v", name, err)
		}
		formats[filepath.Ext(name)] = true
	}
	if !formats[".epub"] || !formats[".azw3"] {
		t.Fatalf("unexpected Calibre formats: %v", formats)
	}
}

func liveCalibre(t *testing.T, image, library, entrypoint string, arguments ...string) string {
	t.Helper()
	return liveDocker(t, append([]string{"run", "--rm", "--network", "none",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--env", "HOME=/tmp", "--env", "CALIBRE_CONFIG_DIR=/tmp/calibre-config", "--env", "QT_QPA_PLATFORM=offscreen",
		"--volume", library + ":/library", "--entrypoint", entrypoint, image,
	}, arguments...)...)
}

func liveRecoverCalibreLibrary(t *testing.T, backup engine.BackupReport, library string) {
	t.Helper()
	archive := filepath.Join(filepath.Dir(backup.ManifestPath), "calibre-library.tar")
	if digest := fmt.Sprintf("%x", sha256.Sum256(readFile(t, archive))); digest != backup.CalibreLibrarySHA256 {
		t.Fatalf("Calibre library archive checksum = %s, want %s", digest, backup.CalibreLibrarySHA256)
	}
	recovered, err := os.MkdirTemp(filepath.Dir(library), "recovered-calibre.")
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("tar", "-xf", archive, "-C", recovered).CombinedOutput(); err != nil {
		t.Fatalf("extract Calibre library: %v\n%s", err, output)
	}
	if output, err := exec.Command("tar", "--compare", "-f", archive, "-C", recovered).CombinedOutput(); err != nil {
		t.Fatalf("compare recovered Calibre library: %v\n%s", err, output)
	}
	if err := os.Rename(library, library+".before-recovery"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(recovered, library); err != nil {
		t.Fatal(err)
	}
}

func liveRestoreDrillConfig(t *testing.T, repository, temporary, productionProject, stagingProject string) string {
	t.Helper()
	path := backupConfig(t, repository, temporary)
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stagingPort := liveFreePort(t)
	replacements := []struct{ old, new string }{
		{"media-production", productionProject},
		{"media-staging", stagingProject},
		{"/srv/media/production", filepath.Join(temporary, "data", "production")},
		{"/srv/media/staging", filepath.Join(temporary, "data", "staging")},
		{"lanBindAddress: 0.0.0.0", "lanBindAddress: 127.0.0.1"},
		{"runtimeUID: 1000", "runtimeUID: " + strconv.Itoa(os.Getuid())},
		{"runtimeGID: 1000", "runtimeGID: " + strconv.Itoa(os.Getgid())},
		{"hardwareTranscoding: auto", "hardwareTranscoding: disabled"},
		{"jellyfin: 18096", "jellyfin: " + strconv.Itoa(stagingPort)},
	}
	configured := string(contents)
	for _, replacement := range replacements {
		configured = strings.ReplaceAll(configured, replacement.old, replacement.new)
	}
	writeFile(t, path, []byte(configured), 0o600)
	return path
}

func liveRestoreDrillCredentials(t *testing.T, temporary string) (string, string, []string) {
	t.Helper()
	credentialsPath := filepath.Join(temporary, "staging-drill.sops.yaml")
	writeFile(t, credentialsPath, []byte("encrypted: true\n"), 0o600)
	binDirectory := filepath.Join(temporary, "live-bin")
	if err := os.MkdirAll(binDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(binDirectory, "sops"), []byte(`#!/bin/sh
case "${4##*/}" in
	staging-drill.sops.yaml) prefix=drill ;;
	production.sops.yaml) prefix=production ;;
	*) prefix=staging ;;
esac
printf 'nordvpn:\n  openvpn:\n    serviceUsername: %s-user\n    servicePassword: %s-password\nprofilarr:\n  apiKey: %s-profilarr-api-key-32-characters\njellyfin:\n  username: %s-household\n  password: %s-jellyfin-password\nqbittorrent:\n  username: %s-household\n  password: %s-qbittorrent-password\n' "$prefix" "$prefix" "$prefix" "$prefix" "$prefix" "$prefix" "$prefix"
`), 0o700)
	runtimeDirectory := filepath.Join(temporary, "runtime")
	environment := append(os.Environ(),
		"PATH="+binDirectory+string(os.PathListSeparator)+os.Getenv("PATH"),
		"XDG_RUNTIME_DIR="+runtimeDirectory,
	)
	return credentialsPath, runtimeDirectory, environment
}

func liveCreateMediaFixture(t *testing.T, image, directory, name string) {
	t.Helper()
	liveDocker(t, "run", "--rm", "--entrypoint", "/usr/lib/jellyfin-ffmpeg/ffmpeg",
		"--volume", directory+":/fixture", image,
		"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=black:s=64x64:d=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "/fixture/"+name,
	)
}

func liveCreateAudiobookFixture(t *testing.T, image, dataRoot, frequency string) string {
	t.Helper()
	directory := filepath.Join(dataRoot, "books/audiobooks/Fixture Author/Restore Drill")
	if err := os.MkdirAll(directory, 0750); err != nil {
		t.Fatal(err)
	}
	liveDocker(t, "run", "--rm", "--network", "none", "--entrypoint", "/usr/lib/jellyfin-ffmpeg/ffmpeg",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--volume", directory+":/fixture", image,
		"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency="+frequency+":duration=1", "/fixture/chapter.wav")
	return filepath.Join(directory, "chapter.wav")
}

func liveWriteVolumeFile(t *testing.T, image, volume, contents string) {
	t.Helper()
	liveDocker(t, "run", "--rm", "--user", "0:0", "--volume", volume+":/target", "--entrypoint", "/bin/sh", image, "-c", "printf '%s' \"$1\" > /target/identity.txt", "write-volume", contents)
}

func liveReadVolumeFile(t *testing.T, image, volume string) string {
	t.Helper()
	return liveDocker(t, "run", "--rm", "--volume", volume+":/source:ro", "--entrypoint", "/bin/cat", image, "/source/identity.txt")
}

func liveConfiguredJellyfinPort(t *testing.T, configPath string) int {
	t.Helper()
	declared, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	return declared.Spec.Environments["staging"].Ports.Jellyfin
}

func liveFreePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func liveDocker(t *testing.T, arguments ...string) string {
	t.Helper()
	command := exec.Command("docker", arguments...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s\n%s", strings.Join(arguments, " "), err, output, stderr.String())
	}
	return strings.TrimSpace(string(output))
}
