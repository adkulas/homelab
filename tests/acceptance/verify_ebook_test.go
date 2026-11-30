package acceptance_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPromotionVerifyEbookDownloadsBothFormats(t *testing.T) {
	verifyEbookFixture(t, ebookVerificationFixture{})
}

func TestPromotionVerifyEbookRecoversBlockedImportAfterRestart(t *testing.T) {
	verifyEbookFixture(t, ebookVerificationFixture{retry: true})
}

func TestPromotionVerifyEbookFailsOnBrokenDownloadDespiteSourceOutage(t *testing.T) {
	verifyEbookFixture(t, ebookVerificationFixture{brokenDownload: true})
}

type ebookVerificationFixture struct {
	retry          bool
	brokenDownload bool
}

func verifyEbookFixture(t *testing.T, fixture ebookVerificationFixture) {
	t.Helper()
	temp := t.TempDir()
	root := filepath.Join(temp, "data")
	torrent := filepath.Join(root, "torrents/books/fixture.epub")
	ready := filepath.Join(root, "books/ebooks/ready/Fixture Author/Fixture Book/fixture.epub")
	ebooks := filepath.Join(root, "books/ebooks")
	inbox := filepath.Join(ebooks, "inbox")
	for _, dir := range []string{inbox, filepath.Dir(torrent), filepath.Dir(ready), filepath.Join(temp, "secrets")} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			t.Fatal(err)
		}
	}
	receipt := filepath.Join(temp, "queries.jsonl")
	writeFile(t, receipt, nil, 0600)
	const hash = "1234567890abcdef1234567890abcdef12345678"
	const epub = "PK\x03\x04synthetic EPUB download"
	digest := sha256.Sum256([]byte(epub))
	inboxCopy := filepath.Join(inbox, fmt.Sprintf("shelfarr-%x.epub", digest))
	logPath := filepath.Join(temp, "calibre.log")
	restartPath := filepath.Join(temp, "restarts")
	shelfarrRestart := filepath.Join(temp, "shelfarr-restart")
	writeFile(t, logPath, nil, 0600)
	script := filepath.Join(repositoryRoot(t), "services/media/import-ebook")
	scan := func() error {
		output, err := exec.Command(script, "--scan", ebooks).CombinedOutput()
		if err != nil {
			return fmt.Errorf("run intake: %w %s", err, output)
		}
		return appendEbookFixtureLog(logPath, output)
	}
	var records int
	var requested atomic.Bool
	var downloaded, ingestions atomic.Int32
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /session/new", "GET /search":
			fmt.Fprint(w, "<meta name=\"csrf-token\" content=\"fixture-csrf\">")
		case "POST /session":
			if r.FormValue("username") != "staging_reader" || r.FormValue("password") != "fixture-jellyfin-password" {
				http.Error(w, "ordinary Shelfarr login required", 401)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "shelfarr-session", Value: "reader", Path: "/"})
			http.Redirect(w, r, "/", 302)
		case "POST /requests":
			if _, err := os.Stat(shelfarrRestart); err != nil {
				http.Error(w, "Shelfarr retained a qBittorrent session from before recovery", 503)
				return
			}
			if _, err := r.Cookie("shelfarr-session"); err != nil || r.FormValue("book_type") != "ebook" || r.FormValue("work_id") != "OL1W" {
				http.Error(w, "ordinary ebook request required", 400)
				return
			}
			writeFile(t, receipt, []byte("{\"workId\":\"OL1W\",\"results\":1}\n"), 0600)
			writeFile(t, torrent, []byte(epub), 0640)
			writeFile(t, ready, []byte(epub), 0640)
			if fixture.retry {
				if err := scan(); err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
			}
			requested.Store(true)
			http.Redirect(w, r, "/requests/1", 302)
		case "GET /requests/1":
			fmt.Fprint(w, "<span role=\"status\">Completed</span>")
		case "POST /api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "qbit-session", Path: "/"})
			fmt.Fprint(w, "Ok.")
		case "GET /api/v2/torrents/info":
			if requested.Load() {
				fmt.Fprintf(w, "[{\"hash\":%q,\"name\":\"fixture.epub\",\"category\":\"books\",\"progress\":1,\"state\":\"stalledUP\",\"save_path\":\"/data/torrents/books\"}]", hash)
			} else {
				fmt.Fprint(w, "[]")
			}
		case "GET /api/v2/torrents/files":
			fmt.Fprintf(w, "[{\"name\":\"fixture.epub\",\"size\":%d,\"progress\":1}]", len(epub))
		case "GET /opds/search", "GET /opds/download/42/epub/", "GET /opds/download/42/azw3/":
			user, password, ok := r.BasicAuth()
			if !ok || user != "admin" || password != "fixture-jellyfin-password" {
				http.Error(w, "Calibre-Web login required", 401)
				return
			}
			switch r.URL.Path {
			case "/opds/search":
				fmt.Fprint(w, "<feed>")
				if fixture.retry && requested.Load() {
					if err := scan(); err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
					if info, err := os.Stat(inboxCopy); err == nil && info.Mode().IsRegular() {
						if err := os.Remove(inboxCopy); err != nil {
							http.Error(w, err.Error(), 500)
							return
						}
						if ingestions.Add(1) == 2 {
							notice := fmt.Sprintf("Added new format for book id 42: %s\n", filepath.Base(inboxCopy))
							if err := appendEbookFixtureLog(logPath, []byte(notice)); err != nil {
								http.Error(w, err.Error(), 500)
								return
							}
						}
						records = 1
					}
				}
				if !fixture.retry && requested.Load() {
					records = 1
				}
				for i := range records {
					fmt.Fprintf(w, "<entry><title>Fixture Book</title><author><name>Fixture Author</name></author><link href=\"/opds/download/%d/epub/\"/><link href=\"/opds/download/%d/azw3/\"/></entry>", 42+i, 42+i)
				}
				fmt.Fprint(w, "</feed>")
			case "/opds/download/42/epub/":
				downloaded.Add(1)
				fmt.Fprint(w, epub)
			case "/opds/download/42/azw3/":
				downloaded.Add(1)
				if fixture.brokenDownload {
					fmt.Fprint(w, "invalid Kindle download")
					return
				}
				fmt.Fprint(w, strings.Repeat("\x00", 60)+"BOOKMOBI"+"fixture content")
			}
		default:
			http.NotFound(w, r)
		}
	})
	qbit := httptest.NewServer(api)
	defer qbit.Close()
	shelf := httptest.NewServer(api)
	defer shelf.Close()
	calibre := httptest.NewServer(api)
	defer calibre.Close()

	declared := string(withoutSeriesAutomation(readFile(t, filepath.Join(repositoryRoot(t), "tests/fixtures/media-stack.yaml"))))
	declared = strings.Replace(declared, "dataRoot: /srv/media/staging", "dataRoot: "+root, 1)
	declared = strings.Replace(declared, "qbittorrent: 18080", fmt.Sprintf("qbittorrent: %d", fixturePort(t, qbit.URL)), 1)
	declared = strings.Replace(declared, "seerr: 15055", fmt.Sprintf("seerr: 15055\n                shelfarr: %d\n                calibre-web: %d", fixturePort(t, shelf.URL), fixturePort(t, calibre.URL)), 1)
	configPath := filepath.Join(temp, "media-stack.yaml")
	writeFile(t, configPath, []byte(declared), 0600)
	writeFile(t, filepath.Join(temp, "secrets/staging.sops.yaml"), []byte("encrypted: true\n"), 0600)
	fixturePath := filepath.Join(temp, "legal-ebook.yaml")
	writeFile(t, fixturePath, []byte(fmt.Sprintf("apiVersion: homelab.media-stack/legal-ebook/v1alpha1\nkind: LegalEbookFixture\nspec:\n  username: staging_reader\n  book: {workId: OL1W, title: Fixture Book, author: Fixture Author}\n  releaseTitle: fixture.epub\n  infoHash: %s\n  sha256: %x\n  timeout: 10s\n  sourceLog: queries.jsonl\n  exerciseRetry: %t\n", hash, digest, fixture.retry)), 0600)
	bin := verifyFixtureTools(t, temp)
	if fixture.retry {
		docker := filepath.Join(bin, "docker")
		if err := os.Rename(docker, docker+".base"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, docker, []byte("#!/bin/sh\n"+
			"case \"$*\" in\n"+
			"  *' logs --no-color --since '*calibre-web) cat >/dev/null; cat \"$EBOOK_LOG\" ;;\n"+
			"  *' restart calibre-web'|*' start calibre-web') cat >/dev/null; printf '.\\n' >> \"$EBOOK_RESTARTS\" ;;\n"+
			"  *' stop calibre-web') cat >/dev/null ;;\n"+
			"  *' probe /tmp/cwa_ingest_processing/'*.processing) cat >/dev/null; printf 'marker\\n' >> \"$EBOOK_RESTARTS\" ;;\n"+
			"  *' exec -T --user '*'/media-stack/import-ebook --scan /media-stack/ebooks') cat >/dev/null; \"$EBOOK_SCRIPT\" --scan \"$EBOOK_ROOT\" | tee -a \"$EBOOK_LOG\" ;;\n"+
			"  *) exec \"$0.base\" \"$@\" ;;\n"+
			"esac\n"), 0700)
	}
	command := exec.Command("go", "run", "./cmd/media-stack", "verify", "--environment", "staging", "--config", configPath,
		"--suite", "promotion", "--legal-ebook-fixture", fixturePath, "--output", "json")
	command.Dir = repositoryRoot(t)
	command.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "VERIFY_PROBE_COUNT="+filepath.Join(temp, "probe-count"), "VERIFY_SHELFARR_RESTART="+shelfarrRestart, "EBOOK_LOG="+logPath, "EBOOK_RESTARTS="+restartPath, "EBOOK_SCRIPT="+script, "EBOOK_ROOT="+ebooks)
	output, err := command.Output()
	if (err != nil) != fixture.brokenDownload {
		t.Fatalf("unexpected ebook Promotion exit: %v\n%s", err, output)
	}
	var report struct {
		Diagnostics []struct{ Code, Status string }
	}
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatalf("decode ebook verification: %v\n%s", err, output)
	}
	statuses := map[string]string{}
	for _, check := range report.Diagnostics {
		statuses[check.Code] = check.Status
	}
	if statuses["VERIFY_EBOOK_SOURCE_UNAVAILABLE"] != "warn" {
		t.Errorf("expected Internet Archive warning\n%s", output)
	}
	for _, code := range []string{"VERIFY_FAIL_CLOSED", "VERIFY_EBOOK_REQUEST", "VERIFY_EBOOK_ACQUIRED"} {
		if statuses[code] != "pass" {
			t.Errorf("%s did not pass\n%s", code, output)
		}
	}
	if fixture.brokenDownload {
		if statuses["VERIFY_EBOOK_FORMATS_FAILED"] != "fail" || statuses["VERIFY_EBOOK_FORMATS"] != "" || downloaded.Load() < 2 {
			t.Fatalf("invalid AZW3 download did not fail verification\n%s", output)
		}
		return
	}
	for _, code := range []string{"VERIFY_EBOOK_FORMATS", "VERIFY_EBOOK_SEED_AVAILABLE"} {
		if statuses[code] != "pass" {
			t.Errorf("%s did not pass\n%s", code, output)
		}
	}
	if fixture.retry {
		if ingestions.Load() != 2 {
			t.Fatalf("expected original ingest and startup inbox replay, got %d", ingestions.Load())
		}
		for _, code := range []string{"VERIFY_EBOOK_IMPORT_FAILURE_OBSERVED", "VERIFY_EBOOK_IMPORT_RETRIED", "VERIFY_EBOOK_NO_DUPLICATE"} {
			if statuses[code] != "pass" {
				t.Errorf("%s did not pass\n%s", code, output)
			}
		}
		if restarts, err := os.ReadFile(restartPath); err != nil || strings.Count(string(restarts), ".") != 2 || !strings.Contains(string(restarts), "marker") {
			t.Fatalf("expected restarts and a stale processing marker: %v, %q", err, restarts)
		}
	}
	if !requested.Load() || downloaded.Load() < 2 {
		t.Fatal("verification must request the ebook and download both formats")
	}
}

func appendEbookFixtureLog(path string, output []byte) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(output)
	return err
}
