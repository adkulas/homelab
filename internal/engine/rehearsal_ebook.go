package engine

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
)

var rehearsalEbookManifests = []string{"legal-ebook.yaml", "legal-ebook-retry.yaml"}

func (scenario *bookRehearsal) loadEbookFixtures() error {
	for i, name := range rehearsalEbookManifests {
		fixture, _, err := loadLegalEbookFixture(filepath.Join(scenario.directory, name))
		if err != nil || fixture.Spec.Username != fixtureReader || fixture.Spec.ExerciseRetry != (i != 0) {
			return rehearsalFailed("EBOOK_FIXTURE_INVALID", "The generated manifests must provide a fresh book and a blocked-handoff retry.")
		}
		scenario.ebookFixtures = append(scenario.ebookFixtures, fixture)
	}
	return nil
}

func startRehearsalCalibre(ctx context.Context, run *rehearsal, client *http.Client) error {
	declared, err := run.request.load()
	if err != nil {
		return rehearsalFailed("CALIBRE_SETUP_FAILED", "Check the disposable Staging declarations.")
	}
	if err := run.checkOwnership(ctx, true); err != nil {
		return err
	}
	run.releasePort("calibre-web")
	password := run.secrets.Jellyfin.Password
	if err := prepareCalibreWeb(ctx, run.plan, declared.Spec.Environments["staging"], declared.Spec.Defaults, run.secrets.BookUsername, password); err != nil {
		return rehearsalFailed("CALIBRE_SETUP_FAILED", "Check the pinned Calibre-Web bootstrap, data directories and Compose mounts.")
	}
	if err := run.checkPorts(ctx, "calibre-web", "calibre-web", 8083); err != nil {
		return err
	}
	catalog := calibreEbookCatalog{client: client, base: run.appURL("calibre-web"), username: run.secrets.BookUsername, password: password}
	if _, err := waitForBookService(ctx, "Calibre-Web catalog", func(ctx context.Context) (bool, error) {
		_, err := catalog.records(ctx, "homelab rehearsal")
		return true, err
	}); err != nil {
		return rehearsalFailed("CALIBRE_SETUP_FAILED", "The disposable Calibre-Web instance did not serve its authenticated OPDS catalog.")
	}
	return nil
}

func (scenario *bookRehearsal) verifyEbooks(ctx context.Context, run *rehearsal, request VerifyRequest) (bool, error) {
	warning := false
	for i, manifest := range rehearsalEbookManifests {
		fixture := scenario.ebookFixtures[i]
		request.legalEbookFixturePath = filepath.Join(scenario.directory, manifest)
		report, verifyErr := (localEngine{}).Verify(ctx, request)
		evidenceName := strings.TrimSuffix(manifest, ".yaml") + "-verification.json"
		warn, evidenceErr := saveEbookVerification(run, evidenceName, fixture, report)
		if evidenceErr != nil {
			return false, evidenceErr
		}
		if verifyErr != nil {
			return false, verifyErr
		}
		warning = warning || warn
	}
	return warning, nil
}

func saveEbookVerification(run *rehearsal, name string, fixture legalEbookFixture, report VerifyReport) (bool, error) {
	type check struct {
		Code   string `json:"code"`
		Status string `json:"status"`
	}
	evidence := struct {
		Schema      string  `json:"schemaVersion"`
		WorkID      string  `json:"workId"`
		InfoHash    string  `json:"infoHash"`
		SHA256      string  `json:"epubSHA256"`
		Diagnostics []check `json:"diagnostics"`
	}{
		Schema: report.SchemaVersion, WorkID: fixture.Spec.Book.WorkID,
		InfoHash: fixture.Spec.InfoHash, SHA256: fixture.Spec.SHA256, Diagnostics: []check{},
	}
	required := []string{
		"VERIFY_TUN_AVAILABLE", "VERIFY_TUNNEL_HEALTHY", "VERIFY_VPN_EGRESS", "VERIFY_FAIL_CLOSED",
		"VERIFY_TUNNEL_RECOVERED", "VERIFY_QBITTORRENT_AUTH_PERSISTED",
		"VERIFY_EBOOK_REQUEST", "VERIFY_EBOOK_ACQUIRED", "VERIFY_EBOOK_READY",
		"VERIFY_EBOOK_FORMATS", "VERIFY_EBOOK_SEED_AVAILABLE",
	}
	if fixture.Spec.ExerciseRetry {
		required = append(required, "VERIFY_EBOOK_IMPORT_FAILURE_OBSERVED", "VERIFY_EBOOK_IMPORT_RETRIED", "VERIFY_EBOOK_NO_DUPLICATE")
	}
	failed := ""
	outcomes := map[string]string{}
	for _, diagnostic := range report.Diagnostics {
		// Keep only the verifier's fixed codes and statuses, without service or
		// command responses, addresses, credentials, or session information.
		evidence.Diagnostics = append(evidence.Diagnostics, check{diagnostic.Code, diagnostic.Status})
		outcomes[diagnostic.Code] = diagnostic.Status
		if diagnostic.Status == "fail" && failed == "" {
			failed = diagnostic.Code
		}
	}
	if err := writeRehearsalJSON(run.directory, name, evidence); err != nil {
		return false, rehearsalFailed("EVIDENCE_WRITE_FAILED", "The sanitized ebook verification report could not be saved.")
	}
	run.report.Evidence = append(run.report.Evidence, name)
	if failed != "" {
		return false, rehearsalFailed("CONTROLLED_VERIFICATION_FAILED", fmt.Sprintf("Inspect %s in %s.", failed, name))
	}
	for _, code := range required {
		if outcomes[code] != "pass" {
			return false, rehearsalFailed("VERIFICATION_INCOMPLETE", "The Staging verifier did not report "+code+".")
		}
	}
	unavailable := outcomes["VERIFY_EBOOK_SOURCE_UNAVAILABLE"] == "warn"
	if !unavailable && outcomes["VERIFY_EBOOK_SOURCE_REACHABLE"] != "pass" {
		return false, rehearsalFailed("VERIFICATION_INCOMPLETE", "The Staging verifier did not report the optional source outcome.")
	}
	return unavailable, nil
}
