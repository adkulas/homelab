package acceptance_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestPromotionVerifyAudiobookDistinguishesControlledProofFromSourceOutage(t *testing.T) {
	for _, scenario := range []string{"playable", "playback-failure", "source-mismatch"} {
		t.Run(scenario, func(t *testing.T) {
			verifyAudiobookFixture(t, scenario)
		})
	}
}

func verifyAudiobookFixture(t *testing.T, scenario string) {
	playable := scenario == "playable"
	t.Helper()
	temp := t.TempDir()
	root := filepath.Join(temp, "data")
	source := filepath.Join(root, "torrents/books/fixture.mp3")
	library := filepath.Join(root, "books/audiobooks/Fixture Author/Playable Book")
	destination := filepath.Join(library, "fixture.mp3")
	for _, dir := range []string{filepath.Dir(source), library, filepath.Join(temp, "secrets")} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			t.Fatal(err)
		}
	}
	sourceLog := filepath.Join(temp, "queries.jsonl")
	writeFile(t, sourceLog, nil, 0600)
	const hash = "1234567890abcdef1234567890abcdef12345678"
	const audio = "fixture audio bytes"
	var mu sync.Mutex
	requests := 0
	scanned := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /session/new", "GET /search":
			fmt.Fprint(w, `<meta name="csrf-token" content="fixture-csrf">`)
		case "POST /session":
			username := r.FormValue("username")
			if (username != "regular_reader" && username != "household") || r.FormValue("password") != "fixture-jellyfin-password" {
				http.Error(w, "wrong household login", 401)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "shelfarr-session", Value: username, Path: "/"})
			http.Redirect(w, r, "/", 302)
		case "POST /requests":
			session, err := r.Cookie("shelfarr-session")
			if err != nil || session.Value != "regular_reader" || r.Header.Get("X-CSRF-Token") != "fixture-csrf" || r.FormValue("book_type") != "audiobook" {
				http.Error(w, "wrong request session or format", 400)
				return
			}
			ids := map[string]int{"OL1W": 1, "OL2W": 2, "OL3W": 3}
			id := ids[r.FormValue("work_id")]
			if id == 0 {
				http.Error(w, "unexpected work", 400)
				return
			}
			requests++
			log, err := os.OpenFile(sourceLog, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				http.Error(w, "append fixture query", 500)
				return
			}
			results := []int{0, 2, 1}[id-1]
			if scenario == "source-mismatch" && id == 1 {
				results = 1
			}
			fmt.Fprintf(log, "{\"workId\":%q,\"results\":%d}\n", r.FormValue("work_id"), results)
			log.Close()
			if id == 3 {
				if err := os.WriteFile(source, []byte(audio), 0640); err != nil {
					http.Error(w, "create fixture audio", 500)
					return
				}
				if err := os.Link(source, destination); err != nil {
					http.Error(w, "import fixture audio", 500)
					return
				}
			}
			http.Redirect(w, r, "/requests/"+strconv.Itoa(id), 302)
		case "GET /requests/1":
			fmt.Fprint(w, "<dt>Next retry</dt>")
		case "GET /requests/2":
			fmt.Fprint(w, "<p>Please review and select a result manually.</p>")
			if session, err := r.Cookie("shelfarr-session"); err == nil && session.Value == "household" {
				fmt.Fprint(w, `<div data-search-result-id="1">Score: 95%</div><div data-search-result-id="2">Score: 95%</div>`)
			}
		case "GET /requests/3":
			fmt.Fprint(w, `<span role="status">Completed</span>`)
		case "POST /api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "qbit-session", Path: "/"})
			fmt.Fprint(w, "Ok.")
		case "GET /api/v2/torrents/info":
			if requests == 3 {
				fmt.Fprintf(w, `[{"hash":"ffffffffffffffffffffffffffffffffffffffff","name":"Fixture Audio Release","category":"books","progress":1},{"hash":%q,"name":"Fixture Audio Release","category":"books","progress":1,"state":"stalledUP","save_path":"/data/torrents/books"}]`, hash)
			} else {
				fmt.Fprint(w, "[]")
			}
		case "GET /api/v2/torrents/files":
			if r.URL.Query().Get("hash") != hash {
				http.Error(w, "wrong fixture torrent", 400)
				return
			}
			fmt.Fprintf(w, `[{"name":"fixture.mp3","size":%d,"progress":1}]`, len(audio))
		case "POST /login":
			fmt.Fprint(w, `{"user":{"accessToken":"fixture-abs-token"}}`)
		case "GET /api/libraries":
			fmt.Fprint(w, `{"libraries":[{"id":"books","name":"Audiobooks","mediaType":"book","folders":[{"fullPath":"/audiobooks"}]}]}`)
		case "POST /api/libraries/books/scan":
			scanned = r.Header.Get("Authorization") == "Bearer fixture-abs-token"
		case "GET /api/libraries/books/items":
			if scanned {
				fmt.Fprint(w, `{"results":[{"id":"fixture-item","media":{"metadata":{"title":"Playable Book"}}}]}`)
			} else {
				fmt.Fprint(w, `{"results":[]}`)
			}
		case "GET /api/items/fixture-item":
			fmt.Fprint(w, `{"media":{"audioFiles":[{"metadata":{"path":"/audiobooks/Fixture Author/Playable Book/fixture.mp3"}}]}}`)
		case "POST /api/items/fixture-item/play":
			fmt.Fprint(w, `{"audioTracks":[{"contentUrl":"/audio/fixture.mp3"}]}`)
		case "GET /audio/fixture.mp3":
			if !playable || r.Header.Get("Authorization") != "Bearer fixture-abs-token" {
				http.Error(w, "fixture playback failure", 503)
				return
			}
			fmt.Fprint(w, audio)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	declared := string(withoutSeriesAutomation(readFile(t, filepath.Join(repositoryRoot(t), "tests/fixtures/media-stack.yaml"))))
	declared = strings.Replace(declared, "dataRoot: /srv/media/staging", "dataRoot: "+root, 1)
	port := strconv.Itoa(fixturePort(t, api.URL))
	declared = strings.Replace(declared, "qbittorrent: 18080", "qbittorrent: "+port, 1)
	// The fixture uses one HTTP listener for service API reads. Use distinct
	// published ports in inventory and override the two book endpoints below.
	audioProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.Config.Handler.ServeHTTP(w, r)
	}))
	defer audioProxy.Close()
	shelfProxy := httptest.NewServer(api.Config.Handler)
	defer shelfProxy.Close()
	declared = strings.Replace(declared, "seerr: 15055", fmt.Sprintf("seerr: 15055\n                shelfarr: %d\n                audiobookshelf: %d", fixturePort(t, shelfProxy.URL), fixturePort(t, audioProxy.URL)), 1)
	configPath := filepath.Join(temp, "media-stack.yaml")
	writeFile(t, configPath, []byte(declared), 0600)
	writeFile(t, filepath.Join(temp, "secrets/staging.sops.yaml"), []byte("encrypted: true\n"), 0600)
	fixturePath := filepath.Join(temp, "legal-audiobook.yaml")
	writeFile(t, fixturePath, []byte(fmt.Sprintf(`apiVersion: homelab.media-stack/legal-audiobook/v1alpha1
kind: LegalAudiobookFixture
spec:
  username: regular_reader
  missing: {workId: OL1W, title: Missing Book, author: Fixture Author}
  ambiguous: {workId: OL2W, title: Ambiguous Book, author: Fixture Author}
  playable: {workId: OL3W, title: Playable Book, author: Fixture Author}
  releaseTitle: Fixture Audio Release
  infoHash: %s
  timeout: 5s
  sourceLog: queries.jsonl
`, hash)), 0600)
	bin := verifyFixtureTools(t, temp)
	command := exec.Command("go", "run", "./cmd/media-stack", "verify", "--environment", "staging", "--config", configPath,
		"--suite", "promotion", "--legal-audiobook-fixture", fixturePath, "--output", "json")
	command.Dir = repositoryRoot(t)
	command.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "VERIFY_PROBE_COUNT="+filepath.Join(temp, "probe-count"))
	stdout, err := command.Output()
	if (err == nil) != playable {
		t.Fatalf("verify exit = %v, output = %s", err, stdout)
	}
	var report struct {
		Diagnostics []struct{ Code, Status string }
	}
	if err := json.Unmarshal(stdout, &report); err != nil {
		t.Fatalf("decode audiobook verification: %v\n%s", err, stdout)
	}
	got := map[string]string{}
	for _, d := range report.Diagnostics {
		got[d.Code] = d.Status
	}
	want := map[string]string{
		"VERIFY_FAIL_CLOSED": "pass", "VERIFY_AUDIOBOOK_RETRY": "pass", "VERIFY_AUDIOBOOK_REVIEW": "pass",
		"VERIFY_AUDIOBOOK_ACQUIRED": "pass", "VERIFY_AUDIOBOOK_HARDLINKED": "pass", "VERIFY_AUDIOBOOK_SEED_AVAILABLE": "pass",
		"VERIFY_AUDIOBOOK_SOURCE_UNAVAILABLE": "warn",
	}
	if scenario == "source-mismatch" {
		mu.Lock()
		requestCount := requests
		mu.Unlock()
		if got["VERIFY_AUDIOBOOK_FIXTURE_MISMATCH"] != "fail" || got["VERIFY_AUDIOBOOK_ACQUIRED"] != "" || requestCount != 1 {
			t.Fatalf("source mismatch did not stop requests and acquisition: %s", stdout)
		}
		return
	}
	if playable {
		want["VERIFY_AUDIOBOOK_PLAYABLE"] = "pass"
	} else {
		want["VERIFY_AUDIOBOOK_PLAYBACK_FAILED"] = "fail"
	}
	for code, status := range want {
		if got[code] != status {
			t.Errorf("%s = %q, want %q\n%s", code, got[code], status, stdout)
		}
	}
}
