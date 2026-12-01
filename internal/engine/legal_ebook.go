package engine

import (
	"context"
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/adkulas/homelab/internal/config"
	"github.com/adkulas/homelab/internal/qbittorrent"
	"github.com/adkulas/homelab/internal/shelfarr"
	"gopkg.in/yaml.v3"
)

type legalEbookFixture struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Spec       struct {
		Username      string   `yaml:"username"`
		Book          bookWork `yaml:"book"`
		ReleaseTitle  string   `yaml:"releaseTitle"`
		InfoHash      string   `yaml:"infoHash"`
		SHA256        string   `yaml:"sha256"`
		Timeout       string   `yaml:"timeout"`
		SourceLog     string   `yaml:"sourceLog"`
		ExerciseRetry bool     `yaml:"exerciseRetry,omitempty"`
	} `yaml:"spec"`
}

var ebookSHA256 = regexp.MustCompile("^[0-9a-f]{64}$")

func loadLegalEbookFixture(path string) (legalEbookFixture, time.Duration, error) {
	var fixture legalEbookFixture
	file, err := os.Open(path)
	if err != nil {
		return fixture, 0, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		return fixture, 0, err
	}
	if decoder.Decode(new(any)) != io.EOF || fixture.APIVersion != "homelab.media-stack/legal-ebook/v1alpha1" || fixture.Kind != "LegalEbookFixture" {
		return fixture, 0, fmt.Errorf("expected one supported legal ebook fixture document")
	}
	spec := fixture.Spec
	duration, err := time.ParseDuration(spec.Timeout)
	if err != nil || duration <= 0 || duration > 30*time.Minute || strings.TrimSpace(spec.Username) == "" ||
		strings.EqualFold(spec.Username, "household") || !openLibraryWorkID.MatchString(spec.Book.WorkID) ||
		strings.TrimSpace(spec.Book.Title) == "" || strings.TrimSpace(spec.Book.Author) == "" ||
		!torrentInfoHash.MatchString(spec.InfoHash) || !ebookSHA256.MatchString(spec.SHA256) || spec.ReleaseTitle == "" || spec.SourceLog == "" {
		return fixture, 0, fmt.Errorf("provide a regular Shelfarr account, Open Library work, release title, v1 info hash, SHA-256, source log, and timeout up to 30m")
	}
	return fixture, duration, nil
}

func verifyLegalEbook(ctx context.Context, plan Plan, declared config.MediaStack, request VerifyRequest, secrets environmentSecrets, report *VerifyReport) {
	fixture, timeout, err := loadLegalEbookFixture(request.legalEbookFixturePath)
	if err != nil {
		report.add("VERIFY_EBOOK_FIXTURE_INVALID", "legal ebook fixture", err.Error(), false)
		return
	}
	spec := fixture.Spec
	if strings.EqualFold(spec.Username, secrets.BookUsername) {
		report.add("VERIFY_EBOOK_FIXTURE_INVALID", "ordinary Shelfarr fixture account", "Use an account distinct from the configured book administrator.", false)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	env := declared.Spec.Environments[request.plan.environment]
	base := func(port int) string {
		return "http://" + environmentAddress(declared.Spec.Defaults.LANBindAddress, port)
	}
	ebooks := filepath.Join(env.DataRoot, "books/ebooks")
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	torrents := qbittorrent.New(base(env.Ports.QBittorrent), client)
	if err := torrents.Login(ctx, secrets.QBittorrent.Username, secrets.QBittorrent.Password); err != nil {
		report.add("VERIFY_EBOOK_ACQUISITION_FAILED", "qBittorrent authentication", err.Error(), false)
		return
	}
	catalog := calibreEbookCatalog{client: client, base: base(env.Ports.CalibreWeb), username: secrets.BookUsername, password: secrets.Jellyfin.Password}
	existing, err := catalog.records(ctx, spec.Book.Title)
	if err != nil {
		report.add("VERIFY_EBOOK_CALIBRE_FAILED", "authenticated Calibre-Web catalog", err.Error(), false)
		return
	}
	present, err := torrents.ContainsTorrent(ctx, spec.InfoHash)
	if err != nil || present || len(existing) != 0 {
		report.add("VERIFY_EBOOK_FIXTURE_NOT_FRESH", "fresh ebook fixture", "Use a disposable Staging project without the fixture torrent or title.", false)
		return
	}
	sourceLog := spec.SourceLog
	if !filepath.IsAbs(sourceLog) {
		sourceLog = filepath.Join(filepath.Dir(request.legalEbookFixturePath), sourceLog)
	}
	log, err := os.Open(sourceLog)
	if err != nil {
		report.add("VERIFY_EBOOK_SOURCE_FAILED", "controlled source query log", err.Error(), false)
		return
	}
	defer log.Close()
	offset, err := log.Seek(0, io.SeekEnd)
	if err != nil {
		report.add("VERIFY_EBOOK_SOURCE_FAILED", "controlled source query log", err.Error(), false)
		return
	}

	var obstruction *ebookHandoffObstruction
	if spec.ExerciseRetry {
		obstruction, err = obstructFixtureHandoff(ebooks, spec.SHA256)
		if err != nil {
			report.add("VERIFY_EBOOK_RETRY_SETUP_FAILED", "controlled watched-inbox obstruction", err.Error(), false)
			return
		}
		defer func() {
			if err := obstruction.clear(); err != nil {
				report.add("VERIFY_EBOOK_RETRY_CLEANUP_FAILED", "controlled watched-inbox obstruction cleanup", err.Error(), false)
			}
		}()
	}
	started := time.Now()
	shelf := shelfarr.New(base(env.Ports.Shelfarr), client, secrets.BookUsername)
	readerPassword := secrets.Jellyfin.Password
	if request.rehearsal != nil {
		readerPassword = request.rehearsal.readerPassword
	}
	path, err := shelf.RequestEbook(ctx, spec.Username, readerPassword, spec.Book.WorkID, spec.Book.Title, spec.Book.Author)
	if err != nil {
		report.add("VERIFY_EBOOK_REQUEST_FAILED", "regular household ebook request", err.Error(), false)
		return
	}
	if err := pollBook(ctx, firstBookDeadline(deadline, time.Now().Add(time.Minute)), func() (bool, error) {
		return observedFixtureSearch(log, offset, spec.Book.WorkID, 1)
	}); err != nil {
		report.add("VERIFY_EBOOK_SOURCE_FAILED", "fresh Prowlarr fixture search", "Check that the selected Environment approves the controlled Prowlarr source and returns one release.", false)
		return
	}
	report.add("VERIFY_EBOOK_REQUEST", "regular household ebook request searched through the controlled Prowlarr source", "", true)

	var torrent qbittorrent.Torrent
	var files []qbittorrent.TorrentFile
	if err := pollBook(ctx, deadline, func() (bool, error) {
		var complete bool
		var err error
		torrent, files, complete, err = torrents.CompletedBook(ctx, spec.ReleaseTitle, spec.InfoHash)
		return complete, err
	}); err != nil || filepath.Clean(torrent.SavePath) != "/data/torrents/books" || len(files) != 1 || files[0].Progress != 1 {
		report.add("VERIFY_EBOOK_ACQUISITION_FAILED", "controlled EPUB torrent in the qBittorrent books category", "Inspect the approved Prowlarr fixture, Shelfarr request details, and qBittorrent books job.", false)
		return
	}
	source, err := dataHostPath(env.DataRoot, filepath.ToSlash(filepath.Join(torrent.SavePath, files[0].Name)))
	books := filepath.Join(env.DataRoot, "torrents/books") + string(filepath.Separator)
	if err != nil || !strings.HasPrefix(source, books) || !matchingEpub(source, spec.SHA256) {
		report.add("VERIFY_EBOOK_ACQUISITION_FAILED", "original torrent EPUB", "Check the completed file and fixture SHA-256 under torrents/books.", false)
		return
	}
	report.add("VERIFY_EBOOK_ACQUIRED", "controlled EPUB completed in the qBittorrent books category", "", true)

	if err := pollBook(ctx, deadline, func() (bool, error) { return shelf.RequestCompleted(ctx, path) }); err != nil {
		report.add("VERIFY_EBOOK_READY_FAILED", "Shelfarr ebook import into ready", "Inspect the Shelfarr request details and books/ebooks/ready permissions.", false)
		return
	}
	ready, err := findReadyEpub(filepath.Join(ebooks, "ready"), spec.SHA256)
	if err != nil || ready == "" {
		report.add("VERIFY_EBOOK_READY_FAILED", "matching, retained EPUB under ready", "Inspect the Shelfarr completed ebook path and expected EPUB digest.", false)
		return
	}
	report.add("VERIFY_EBOOK_READY", "Shelfarr published the complete original EPUB into ready", "", true)

	var recovery ebookRecovery
	if obstruction != nil {
		recovery = ebookRecovery{plan: plan, catalog: catalog, title: spec.Book.Title, ready: ready, sha: spec.SHA256, inboxCopy: obstruction.path}
		if err := recovery.observeBlocked(ctx, started); err != nil {
			report.add("VERIFY_EBOOK_IMPORT_FAILURE_MISSED", "operator-visible handoff failure with retained ready source", err.Error(), false)
			return
		}
		report.add("VERIFY_EBOOK_IMPORT_FAILURE_OBSERVED", "Calibre logs name the occupied inbox destination and retain the ready source", "", true)
		restarted := time.Now()
		if _, err := runDockerCompose(ctx, plan, "restart", "calibre-web"); err != nil {
			report.add("VERIFY_EBOOK_IMPORT_RETRY_FAILED", "restart Calibre with the handoff blocked", "Inspect the disposable Calibre-Web container.", false)
			return
		}
		if err := recovery.observeBlocked(ctx, restarted); err != nil {
			report.add("VERIFY_EBOOK_IMPORT_RETRY_FAILED", "pending handoff after Calibre restarts", err.Error(), false)
			return
		}
		if err := obstruction.clear(); err != nil {
			report.add("VERIFY_EBOOK_IMPORT_RETRY_FAILED", "remove the controlled inbox obstruction", err.Error(), false)
			return
		}
	}

	var bookID string
	if err := pollBook(ctx, deadline, func() (bool, error) {
		records, err := catalog.records(ctx, spec.Book.Title)
		if err != nil {
			return false, err
		}
		if len(records) > 1 {
			return false, fmt.Errorf("Calibre-Web shows multiple records for the fixture title")
		}
		if len(records) == 0 {
			return false, nil
		}
		bookID, err = catalog.verifyDownloads(ctx, records[0], spec.SHA256)
		return bookID != "", err
	}); err != nil {
		report.add("VERIFY_EBOOK_FORMATS_FAILED", "one Calibre-Web record with authenticated EPUB and AZW3 downloads", err.Error()+". Inspect the Calibre-Web process logs, inbox and failed imports.", false)
		return
	}
	report.add("VERIFY_EBOOK_FORMATS", "authenticated downloads of the original EPUB and AZW3 on one Calibre-Web record", "", true)
	if obstruction != nil {
		report.add("VERIFY_EBOOK_IMPORT_RETRIED", "correction resumes the retained EPUB handoff and produces one complete record", "", true)
		if err := recovery.verifyReprocessing(ctx, declared.Spec.Defaults, bookID, started); err != nil {
			report.add("VERIFY_EBOOK_DUPLICATE_CHECK_FAILED", "one stable Calibre-Web record after restart and repeated processing", err.Error(), false)
			return
		}
		report.add("VERIFY_EBOOK_NO_DUPLICATE", "restart and repeated processing retain one publication and the original Calibre-Web record", "", true)
	}

	current, _, complete, err := torrents.CompletedBook(ctx, spec.ReleaseTitle, spec.InfoHash)
	if err != nil || !complete || !strings.HasSuffix(current.State, "UP") || current.State == "stoppedUP" || current.State == "pausedUP" ||
		!matchingEpub(source, spec.SHA256) || !matchingEpub(ready, spec.SHA256) {
		report.add("VERIFY_EBOOK_SEED_FAILED", "unchanged ready and seeding EPUB files", "Inspect the ready source and qBittorrent books job and seeding policy.", false)
		return
	}
	report.add("VERIFY_EBOOK_SEED_AVAILABLE", "unchanged ready and torrent payload with seeding available", "", true)
}

func firstBookDeadline(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func matchingEpub(path, sha string) bool {
	if !strings.EqualFold(filepath.Ext(path), ".epub") || checkDestroyAncestors(path) != nil {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	digest, err := bookDigest(path)
	return err == nil && fmt.Sprintf("%x", digest) == sha
}

func findReadyEpub(root, sha string) (string, error) {
	var match string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && matchingEpub(path, sha) {
			match = path
			return fs.SkipAll
		}
		return nil
	})
	return match, err
}

type calibreEbookCatalog struct {
	client                   *http.Client
	base, username, password string
}

type calibreEbookRecord struct {
	id, epub, azw3 string
}

func (r calibreEbookRecord) complete() bool {
	return r.epub != "" && r.azw3 != ""
}

var calibreEbookDownload = regexp.MustCompile("^/opds/download/([1-9][0-9]*)/(epub|azw3)/$")

func (c calibreEbookCatalog) records(ctx context.Context, title string) ([]calibreEbookRecord, error) {
	res, err := c.get(ctx, "/opds/search?query="+url.QueryEscape(title))
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var feed struct {
		XMLName xml.Name `xml:"feed"`
		Entries []struct {
			Title string `xml:"title"`
			Links []struct {
				Href string `xml:"href,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}
	if err := xml.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&feed); err != nil {
		return nil, fmt.Errorf("Calibre-Web returned an invalid OPDS feed")
	}
	var records []calibreEbookRecord
	for _, entry := range feed.Entries {
		if entry.Title != title {
			continue
		}
		var record calibreEbookRecord
		for _, link := range entry.Links {
			match := calibreEbookDownload.FindStringSubmatch(link.Href)
			if match == nil {
				continue
			}
			if record.id != "" && record.id != match[1] {
				return nil, fmt.Errorf("Calibre-Web format links reference different record IDs")
			}
			record.id = match[1]
			if match[2] == "epub" {
				record.epub = link.Href
			} else {
				record.azw3 = link.Href
			}
		}
		records = append(records, record)
	}
	return records, nil
}

func (c calibreEbookCatalog) verifyDownloads(ctx context.Context, record calibreEbookRecord, expected string) (string, error) {
	if !record.complete() {
		return "", nil
	}
	res, err := c.get(ctx, record.epub)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	_, err = io.Copy(digest, res.Body)
	res.Body.Close()
	if err != nil || fmt.Sprintf("%x", digest.Sum(nil)) != expected {
		return "", fmt.Errorf("Calibre-Web EPUB download differs from the acquired original")
	}

	res, err = c.get(ctx, record.azw3)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	header := make([]byte, 78)
	if _, err := io.ReadFull(res.Body, header); err != nil || string(header[60:68]) != "BOOKMOBI" {
		return "", fmt.Errorf("Calibre-Web AZW3 download has no Kindle book header")
	}
	if size, err := io.Copy(io.Discard, res.Body); err != nil || size == 0 {
		return "", fmt.Errorf("Calibre-Web AZW3 download is empty or incomplete")
	}
	return record.id, nil
}

func (c calibreEbookCatalog) verifyLogin(ctx context.Context) error {
	res, err := c.get(ctx, "/opds")
	if err != nil {
		return err
	}
	return res.Body.Close()
}

func (c calibreEbookCatalog) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, fmt.Errorf("build Calibre-Web request")
	}
	req.SetBasicAuth(calibreUsername(c.username), c.password)
	res, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reach Calibre-Web: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("Calibre-Web returned HTTP %d", res.StatusCode)
	}
	return res, nil
}
