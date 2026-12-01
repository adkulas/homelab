package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/adkulas/homelab/internal/audiobookshelf"
	"github.com/adkulas/homelab/internal/jellyfin"
	"github.com/adkulas/homelab/internal/prowlarr"
	"github.com/adkulas/homelab/internal/qbittorrent"
	"github.com/adkulas/homelab/internal/shelfarr"
)

const (
	bookHelperImage   = "docker.io/library/python@sha256:c5ba3deef00c7758561a0f03c26f44f10589263d40e732b8748e0d1f38f6dd89"
	fixtureSource     = "rehearsal-source"
	fixtureSeed       = "rehearsal-seed"
	fixtureDefinition = "homelabbookfixture"
	fixtureReader     = "staging_reader"
	fixtureSourcePort = "18771"
	fixtureSeedPort   = "18772"
	fixtureBase       = "http://" + fixtureSource + ":" + fixtureSourcePort
	fixtureWebseed    = "http://127.0.0.1:" + fixtureSeedPort
	fixtureManifest   = "legal-audiobook.yaml"
)

type bookRehearsal struct {
	ebooks         bool
	ebookFixtures  []legalEbookFixture
	directory      string
	fixture        legalAudiobookFixture
	prowlarr       *prowlarr.Client
	readerPassword string
}

func (scenario *bookRehearsal) services() []string {
	if scenario.ebooks {
		return []string{"qbittorrent", "prowlarr", "shelfarr", "calibre-web"}
	}
	return []string{"qbittorrent", "prowlarr", "shelfarr", "audiobookshelf"}
}

func (*bookRehearsal) tools() []rehearsalTool {
	return []rehearsalTool{{"curl", "Install curl for the verifier's outbound HTTPS observation.", "--version"}}
}

func (scenario *bookRehearsal) configure(run *rehearsal, services map[string]map[string]any, configs map[string]any) error {
	scenario.directory = filepath.Join(run.working, "fixture")
	if err := os.Mkdir(scenario.directory, 0o700); err != nil {
		return blocker("FIXTURE_DIRECTORY_UNAVAILABLE", "Check write access for the controlled audiobook fixture.")
	}
	script, err := os.ReadFile(filepath.Join(run.options.Root, "services", "media", "fixtures", "audiobook-source.py"))
	if err != nil {
		return blocker("FIXTURE_GENERATOR_UNAVAILABLE", "Use a checkout containing the generated audiobook source script.")
	}
	run.report.FixtureDigest = checksum(script)
	scriptPath := filepath.Join(run.working, "audiobook-source.py")
	if err := os.WriteFile(scriptPath, script, 0o600); err != nil {
		return blocker("FIXTURE_GENERATOR_UNAVAILABLE", "Check write access for the controlled audiobook fixture.")
	}
	if err := run.shareBookConfigs(services["shelfarr"], configs); err != nil {
		return err
	}
	if scenario.ebooks {
		if err := run.shareBookConfigs(services["calibre-web"], configs); err != nil {
			return err
		}
	}
	if environment, ok := services["shelfarr"]["environment"].(map[string]any); ok {
		environment["MEDIA_STACK_APPROVED_BOOK_SOURCES"] = fixtureDefinition
	} else {
		return blocker("BOOK_POLICY_UNAVAILABLE", "Check the rendered Shelfarr environment.")
	}
	definition := filepath.Join(scenario.directory, fixtureDefinition+".yml")
	addRehearsalMount(services["prowlarr"], definition, "/config/Definitions/Custom/"+fixtureDefinition+".yml")

	for _, name := range []string{fixtureSource, fixtureSeed} {
		helper := map[string]any{
			"image":       bookHelperImage,
			"user":        fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
			"environment": map[string]string{"PYTHONDONTWRITEBYTECODE": "1"},
			"command":     []string{"python3", "/audiobook-source.py", "/fixture"},
		}
		addRehearsalMount(helper, scriptPath, "/audiobook-source.py")
		if name == fixtureSource {
			helper["networks"] = []string{"application"}
			helper["volumes"] = append(helper["volumes"].([]any), rehearsalBind(scenario.directory, "/fixture", false))
			helper["command"] = append(helper["command"].([]string), "--base", fixtureBase, "--webseed", fixtureWebseed, "--username", fixtureReader, "--port", fixtureSourcePort)
			if scenario.ebooks {
				helper["command"] = append(helper["command"].([]string), "--ebooks")
			}
		} else {
			helper["network_mode"] = "service:gluetun"
			addRehearsalMount(helper, scenario.directory, "/fixture")
			helper["command"] = append(helper["command"].([]string), "--seed-only", "--port", fixtureSeedPort)
		}
		services[name] = helper
	}
	return nil
}

// Bind rendered configs explicitly so the rehearsal can use stdin and a
// private temporary Compose file across daemon contexts.
func (run *rehearsal) shareBookConfigs(service map[string]any, configs map[string]any) error {
	mounts, _ := service["configs"].([]any)
	for _, entry := range mounts {
		mount, _ := entry.(map[string]any)
		name, _ := mount["source"].(string)
		target, _ := mount["target"].(string)
		definition, _ := configs[name].(map[string]any)
		content, _ := definition["content"].(string)
		if name == "" || target == "" || content == "" {
			return blocker("BOOK_POLICY_UNAVAILABLE", "Check the rendered book application Compose configs.")
		}
		file := filepath.Join(run.working, name)
		if err := os.WriteFile(file, []byte(strings.ReplaceAll(content, "$$", "$")), 0o644); err != nil {
			return blocker("BOOK_POLICY_UNAVAILABLE", "Check write access for the rendered book application policies.")
		}
		addRehearsalMount(service, file, target)
	}
	delete(service, "configs")
	return nil
}

func rehearsalBind(source, target string, readOnly bool) map[string]any {
	return map[string]any{
		"type": "bind", "source": source, "target": target, "read_only": readOnly,
		"bind": map[string]bool{"create_host_path": false},
	}
}

func addRehearsalMount(service map[string]any, source, target string) {
	mounts, _ := service["volumes"].([]any)
	service["volumes"] = append(mounts, rehearsalBind(source, target, true))
}

func (run *rehearsal) appURL(name string) string {
	return fmt.Sprintf("http://127.0.0.1:%d", run.report.Ports[name])
}

func (scenario *bookRehearsal) start(ctx context.Context, run *rehearsal) error {
	if err := scenario.createCredentials(run); err != nil {
		return err
	}
	if err := run.startServices(ctx, "qbittorrent", fixtureSource); err != nil {
		return err
	}
	if err := scenario.startQBittorrent(ctx, run); err != nil {
		return err
	}
	if err := scenario.awaitManifest(ctx); err != nil {
		return err
	}
	for _, app := range []struct {
		name   string
		target int
	}{{"prowlarr", 9696}, {"shelfarr", 80}} {
		run.releasePort(app.name)
		if err := run.startServices(ctx, app.name); err != nil {
			return err
		}
		if err := run.checkPorts(ctx, app.name, app.name, app.target); err != nil {
			return err
		}
	}
	key, err := waitForServiceAPIKey(ctx, run.plan, "prowlarr", "Prowlarr", 60*time.Second)
	if err != nil {
		return rehearsalFailed("PROWLARR_API_UNAVAILABLE", "Prowlarr did not publish its API key before the deadline.")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	scenario.prowlarr = prowlarr.New(run.appURL("prowlarr"), key, client)
	if err := waitForProwlarrReady(ctx, scenario.prowlarr, 90*time.Second); err != nil {
		return rehearsalFailed("PROWLARR_API_UNAVAILABLE", "Prowlarr did not answer its authenticated status endpoint before the deadline.")
	}
	if err := scenario.startBookApps(ctx, run, client, key); err != nil {
		return err
	}
	return run.startServices(ctx, fixtureSeed)
}

func (scenario *bookRehearsal) createCredentials(run *rehearsal) error {
	passwords := make([]string, 3)
	for i := range passwords {
		value, err := randomRehearsalID()
		if err != nil {
			return blocker("APPLICATION_CREDENTIALS_UNAVAILABLE", "Check the Host random number source.")
		}
		passwords[i] = "Aa1" + value
		if !shelfarr.AcceptsInitialPassword(passwords[i]) {
			return blocker("APPLICATION_CREDENTIALS_INVALID", "Check the pinned application password requirements.")
		}
	}
	run.secrets.BookUsername = "rehearsal"
	run.secrets.Jellyfin = jellyfin.Credentials{Username: "rehearsal", Password: passwords[0]}
	run.secrets.QBittorrent = qbittorrent.Credentials{Username: "rehearsal", Password: passwords[1]}
	scenario.readerPassword = passwords[2]
	return nil
}

func (*bookRehearsal) startQBittorrent(ctx context.Context, run *rehearsal) error {
	started, err := qbittorrentContainerStart(ctx, run.plan)
	if err != nil {
		return rehearsalFailed("QBITTORRENT_API_UNAVAILABLE", "Docker could not identify the current qBittorrent container startup.")
	}
	client := qbittorrent.New(run.appURL("qbittorrent"), &http.Client{Timeout: 10 * time.Second})
	creds := run.secrets.QBittorrent
	if err := client.Bootstrap(ctx, creds, func(ctx context.Context) (string, bool, error) {
		return currentTemporaryQBittorrentPassword(ctx, run.plan, started)
	}, 90*time.Second, time.Second); err != nil {
		return rehearsalFailed("QBITTORRENT_API_UNAVAILABLE", "qBittorrent did not accept its disposable login before the deadline.")
	}
	if _, err := client.ReconcileAcquisitionPolicy(ctx); err != nil {
		return rehearsalFailed("QBITTORRENT_POLICY_FAILED", "Check the pinned qBittorrent books category and acquisition policy.")
	}
	return nil
}

func (scenario *bookRehearsal) startBookApps(ctx context.Context, run *rehearsal, client *http.Client, prowlarrKey string) error {
	shelf := shelfarr.New(run.appURL("shelfarr"), client, run.secrets.BookUsername)
	setup, err := waitForBookService(ctx, "Shelfarr login", shelf.NeedsSetup)
	password := run.secrets.Jellyfin.Password
	if err != nil || !setup || shelf.Initialize(ctx, password) != nil {
		return rehearsalFailed("SHELFARR_SETUP_FAILED", "Shelfarr did not accept initialization on its disposable loopback port.")
	}
	if err := shelf.Reconcile(ctx, password, ""); err != nil {
		return rehearsalFailed("SHELFARR_SETUP_FAILED", "Shelfarr did not accept the disposable application settings.")
	}
	if err := shelf.ReconcileAcquisition(ctx, password, shelfarr.Acquisition{
		ProwlarrKey: prowlarrKey, QBittorrentURL: qbittorrent.InternalURL(run.report.Ports["qbittorrent"]),
		QBittorrentUsername: run.secrets.QBittorrent.Username, QBittorrentPassword: run.secrets.QBittorrent.Password,
	}); err != nil {
		return rehearsalFailed("SHELFARR_ACQUISITION_SETUP_FAILED", "Check Shelfarr's connection settings for the disposable Prowlarr and qBittorrent services.")
	}

	if scenario.ebooks {
		return startRehearsalCalibre(ctx, run, client)
	}
	run.releasePort("audiobookshelf")
	if err := run.startServices(ctx, "audiobookshelf"); err != nil {
		return err
	}
	if err := run.checkPorts(ctx, "audiobookshelf", "audiobookshelf", 80); err != nil {
		return err
	}
	audio := audiobookshelf.Client{URL: run.appURL("audiobookshelf"), HTTP: client}
	initialized, err := waitForBookService(ctx, "Audiobookshelf status", audio.Initialized)
	creds := audiobookshelf.Credentials{Username: run.secrets.Jellyfin.Username, Password: password}
	if err != nil || initialized || audio.Initialize(ctx, creds) != nil || audio.ReconcileLibrary(ctx, creds) != nil {
		return rehearsalFailed("AUDIOBOOKSHELF_SETUP_FAILED", "Audiobookshelf did not accept initialization, login, and library setup.")
	}
	return nil
}

func (scenario *bookRehearsal) awaitManifest(ctx context.Context) error {
	bound, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	for {
		definition, err := os.Stat(filepath.Join(scenario.directory, fixtureDefinition+".yml"))
		if err == nil && definition.Mode().IsRegular() && definition.Size() > 0 {
			if scenario.ebooks {
				return scenario.loadEbookFixtures()
			}
			fixture, _, err := loadLegalAudiobookFixture(filepath.Join(scenario.directory, fixtureManifest))
			if err != nil || fixture.Spec.Username != fixtureReader || len(fixture.Spec.AmbiguousInfoHashes) != 2 {
				return rehearsalFailed("AUDIOBOOK_FIXTURE_INVALID", "The generated fixture must have the pinned reader and two competing release hashes.")
			}
			scenario.fixture = fixture
			return nil
		}
		if !rehearsalPause(bound) {
			return rehearsalFailed("AUDIOBOOK_FIXTURE_GENERATION_FAILED", "Check the pinned Python helper image and run directory bind mounts.")
		}
	}
}

type rehearsalReceipt struct {
	WorkID  string `json:"workId"`
	Results int    `json:"results"`
}

func (scenario *bookRehearsal) fixtures(ctx context.Context, run *rehearsal) error {
	shelf := shelfarr.New(run.appURL("shelfarr"), shelfarrHTTPClient(), run.secrets.BookUsername)
	if err := shelf.CreateReader(ctx, run.secrets.Jellyfin.Password, fixtureReader, scenario.readerPassword); err != nil {
		return rehearsalFailed("SHELFARR_READER_REJECTED", "Shelfarr did not accept and authenticate the fixture's ordinary account.")
	}
	readinessName := "Homelab Audiobook Fixture"
	if scenario.ebooks {
		readinessName = "Homelab Ebook Fixture"
	}
	if err := scenario.prowlarr.RegisterControlledSource(ctx, fixtureDefinition, readinessName, fixtureBase+"/"); err != nil {
		return rehearsalFailed("PROWLARR_FIXTURE_UNREACHABLE", "Prowlarr could not test and register the controlled Cardigann source in its empty catalog.")
	}
	type sourceCheck struct {
		work   bookWork
		hashes []string
	}
	spec := scenario.fixture.Spec
	checks := []sourceCheck{
		{work: spec.Missing},
		{work: spec.Ambiguous, hashes: spec.AmbiguousInfoHashes},
		{work: spec.Playable, hashes: []string{spec.InfoHash}},
	}
	if scenario.ebooks {
		checks = nil
		for _, fixture := range scenario.ebookFixtures {
			checks = append(checks, sourceCheck{work: fixture.Spec.Book, hashes: []string{fixture.Spec.InfoHash}})
		}
	}
	for _, check := range checks {
		// Use a distinct query so this readiness probe cannot satisfy the
		// verifier's requirement for a fresh receipt after the request.
		address := fixtureBase + "/search?q=" + url.QueryEscape(check.work.Title+" rehearsal-readiness")
		output, err := runDockerCompose(ctx, run.plan, "exec", "-T", "prowlarr", "curl", "--fail", "--silent", "--max-time", "10", address)
		var response struct{ Releases []struct{ Hash string } }
		if err != nil || json.Unmarshal(output, &response) != nil || response.Releases == nil || len(response.Releases) != len(check.hashes) {
			return rehearsalFailed("BOOK_FIXTURE_MISMATCH", "The source did not return the expected candidates from Prowlarr's network.")
		}
		seen := map[string]bool{}
		for _, release := range response.Releases {
			if seen[release.Hash] || !slices.Contains(check.hashes, release.Hash) {
				return rehearsalFailed("BOOK_FIXTURE_MISMATCH", "A controlled candidate did not match its generated torrent hash.")
			}
			seen[release.Hash] = true
		}
	}
	return scenario.seedReady(ctx, run)
}

func (scenario *bookRehearsal) seedReady(ctx context.Context, run *rehearsal) error {
	bound, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	release := scenario.fixture.Spec.ReleaseTitle
	if scenario.ebooks {
		release = scenario.ebookFixtures[0].Spec.ReleaseTitle
	}
	address := fixtureWebseed + "/" + url.PathEscape(release)
	for {
		output, err := runDockerCompose(bound, run.plan, "exec", "-T", "qbittorrent",
			"curl", "--fail", "--silent", "--max-time", "5", "--range", "0-11", address)
		wav := len(output) == 12 && string(output[:4]) == "RIFF" && string(output[8:]) == "WAVE"
		epub := len(output) == 12 && string(output[:4]) == "PK\x03\x04"
		if err == nil && (scenario.ebooks && epub || !scenario.ebooks && wav) {
			return nil
		}
		if !rehearsalPause(bound) {
			return rehearsalFailed("BOOK_WEBSEED_UNREACHABLE", "qBittorrent could not read the synthetic book from its own Gluetun namespace.")
		}
	}
}

func (scenario *bookRehearsal) verify(ctx context.Context, run *rehearsal) (bool, error) {
	request := VerifyRequest{
		plan: run.request, suite: "promotion",
		rehearsal: &rehearsalVerification{
			plan: run.plan, secrets: run.secrets, readerPassword: scenario.readerPassword,
			beforeInterruption: run.checkVPNPair,
			afterRecovery: func(ctx context.Context) error {
				if err := run.checkOwnership(ctx, true); err != nil {
					return err
				}
				if _, err := runDockerCompose(ctx, run.plan, "up", "-d", "--no-deps", "--force-recreate", fixtureSeed); err != nil {
					return rehearsalFailed("BOOK_WEBSEED_REATTACH_FAILED", "Docker could not attach the webseed to the recovered Gluetun namespace.")
				}
				return scenario.seedReady(ctx, run)
			},
		},
	}
	if scenario.ebooks {
		return scenario.verifyEbooks(ctx, run, request)
	}
	request.legalAudiobookFixturePath = filepath.Join(scenario.directory, fixtureManifest)
	report, verifyErr := (localEngine{}).Verify(ctx, request)
	return scenario.saveVerification(run, report, verifyErr)
}

var requiredAudiobookChecks = []string{
	"VERIFY_TUN_AVAILABLE", "VERIFY_TUNNEL_HEALTHY", "VERIFY_VPN_EGRESS", "VERIFY_FAIL_CLOSED",
	"VERIFY_TUNNEL_RECOVERED", "VERIFY_QBITTORRENT_AUTH_PERSISTED", "VERIFY_AUDIOBOOK_RETRY",
	"VERIFY_AUDIOBOOK_REVIEW", "VERIFY_AUDIOBOOK_REQUEST", "VERIFY_AUDIOBOOK_ACQUIRED",
	"VERIFY_AUDIOBOOK_SEED_AVAILABLE", "VERIFY_AUDIOBOOK_PLAYABLE", "VERIFY_AUDIOBOOK_AMBIGUOUS_HELD",
}

var extraAudiobookChecks = []string{
	"VERIFY_SERVER_SELECTION_EMPTY", "VERIFY_TUN_UNAVAILABLE", "VERIFY_INVALID_SERVICE_CREDENTIALS",
	"VERIFY_TUNNEL_UNHEALTHY", "VERIFY_HOST_EGRESS_UNAVAILABLE", "VERIFY_EGRESS_LEAKED",
	"VERIFY_RECOVERY_FAILED", "VERIFY_QBITTORRENT_AUTH_FAILED", "VERIFY_AUDIOBOOK_FIXTURE_INVALID",
	"VERIFY_AUDIOBOOK_ACQUISITION_FAILED", "VERIFY_AUDIOBOOK_FIXTURE_NOT_FRESH", "VERIFY_AUDIOBOOK_REQUEST_FAILED",
	"VERIFY_AUDIOBOOK_SOURCE_FAILED", "VERIFY_AUDIOBOOK_FIXTURE_MISMATCH", "VERIFY_AUDIOBOOK_AMBIGUOUS_DISPATCH_FAILED",
	"VERIFY_AUDIOBOOK_RETRY_FAILED", "VERIFY_AUDIOBOOK_REVIEW_FAILED", "VERIFY_AUDIOBOOK_IMPORT_FAILED",
	"VERIFY_AUDIOBOOK_SCAN_FAILED", "VERIFY_AUDIOBOOK_PLAYBACK_FAILED", "VERIFY_AUDIOBOOK_SEED_FAILED",
	"VERIFY_AUDIOBOOK_HARDLINKED", "VERIFY_AUDIOBOOK_HARDLINK_UNAVAILABLE", "VERIFY_AUDIOBOOK_SOURCE_UNAVAILABLE",
	"VERIFY_AUDIOBOOK_SOURCE_REACHABLE",
}

func (scenario *bookRehearsal) saveVerification(run *rehearsal, report VerifyReport, verifyErr error) (bool, error) {
	// Keep only fixed diagnostic codes and statuses. Service responses, cookies,
	// tokens, public addresses and command output never enter retained evidence.
	type check struct {
		Code   string `json:"code"`
		Status string `json:"status"`
	}
	evidence := struct {
		SchemaVersion    string             `json:"schemaVersion"`
		Diagnostics      []check            `json:"diagnostics"`
		FreshSearches    []rehearsalReceipt `json:"freshSearches"`
		AcquiredInfoHash string             `json:"acquiredInfoHash,omitempty"`
		HeldInfoHashes   []string           `json:"heldInfoHashes,omitempty"`
	}{SchemaVersion: report.SchemaVersion, Diagnostics: []check{}, FreshSearches: []rehearsalReceipt{}}
	outcomes := map[string]string{}
	warning := false
	failureCode := ""
	for _, diagnostic := range report.Diagnostics {
		if !slices.Contains(requiredAudiobookChecks, diagnostic.Code) && !slices.Contains(extraAudiobookChecks, diagnostic.Code) {
			continue
		}
		if diagnostic.Status != "pass" && diagnostic.Status != "fail" && diagnostic.Status != "warn" {
			continue
		}
		evidence.Diagnostics = append(evidence.Diagnostics, check{diagnostic.Code, diagnostic.Status})
		outcomes[diagnostic.Code] = diagnostic.Status
		warning = warning || diagnostic.Status == "warn"
		if diagnostic.Status == "fail" && failureCode == "" {
			failureCode = diagnostic.Code
		}
	}
	spec := scenario.fixture.Spec
	for _, observation := range []struct {
		code    string
		work    bookWork
		results int
	}{
		{"VERIFY_AUDIOBOOK_RETRY", spec.Missing, 0}, {"VERIFY_AUDIOBOOK_REVIEW", spec.Ambiguous, 2},
		{"VERIFY_AUDIOBOOK_REQUEST", spec.Playable, 1},
	} {
		if outcomes[observation.code] == "pass" {
			evidence.FreshSearches = append(evidence.FreshSearches, rehearsalReceipt{observation.work.WorkID, observation.results})
		}
	}
	if outcomes["VERIFY_AUDIOBOOK_ACQUIRED"] == "pass" {
		evidence.AcquiredInfoHash = strings.ToLower(spec.InfoHash)
	}
	if outcomes["VERIFY_AUDIOBOOK_AMBIGUOUS_HELD"] == "pass" {
		evidence.HeldInfoHashes = spec.AmbiguousInfoHashes
	}
	if err := writeRehearsalJSON(run.directory, "verification.json", evidence); err != nil {
		return false, rehearsalFailed("EVIDENCE_WRITE_FAILED", "The sanitized verification report could not be saved.")
	}
	run.report.Evidence = append(run.report.Evidence, "verification.json")
	if verifyErr != nil {
		return false, verifyErr
	}
	if report.Failed() {
		return false, rehearsalFailed("CONTROLLED_VERIFICATION_FAILED", "The Staging verifier failed; inspect "+failureCode+" in verification.json.")
	}
	for _, code := range requiredAudiobookChecks {
		if outcomes[code] != "pass" {
			return false, rehearsalFailed("VERIFICATION_INCOMPLETE", "The Staging verifier did not report "+code+".")
		}
	}
	if (outcomes["VERIFY_AUDIOBOOK_HARDLINKED"] != "pass" && outcomes["VERIFY_AUDIOBOOK_HARDLINK_UNAVAILABLE"] != "warn") ||
		(outcomes["VERIFY_AUDIOBOOK_SOURCE_REACHABLE"] != "pass" && outcomes["VERIFY_AUDIOBOOK_SOURCE_UNAVAILABLE"] != "warn") {
		return false, rehearsalFailed("VERIFICATION_INCOMPLETE", "The verifier did not report inode observation and the optional source outcome.")
	}
	return warning, nil
}
