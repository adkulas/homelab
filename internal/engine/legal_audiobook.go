package engine

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/adkulas/homelab/internal/audiobookshelf"
	"github.com/adkulas/homelab/internal/config"
	"github.com/adkulas/homelab/internal/qbittorrent"
	"github.com/adkulas/homelab/internal/shelfarr"
	"gopkg.in/yaml.v3"
)

type bookWork struct {
	WorkID string `yaml:"workId"`
	Title  string `yaml:"title"`
	Author string `yaml:"author"`
}

type legalAudiobookFixture struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Spec       struct {
		Username            string   `yaml:"username"`
		Playable            bookWork `yaml:"playable"`
		Missing             bookWork `yaml:"missing"`
		Ambiguous           bookWork `yaml:"ambiguous"`
		ReleaseTitle        string   `yaml:"releaseTitle"`
		AmbiguousInfoHashes []string `yaml:"ambiguousInfoHashes,omitempty"`
		InfoHash            string   `yaml:"infoHash"`
		Timeout             string   `yaml:"timeout"`
		SourceLog           string   `yaml:"sourceLog"`
	} `yaml:"spec"`
}

var openLibraryWorkID = regexp.MustCompile(`^OL[1-9][0-9]*W$`)
var torrentInfoHash = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)

func loadLegalAudiobookFixture(path string) (legalAudiobookFixture, time.Duration, error) {
	var fixture legalAudiobookFixture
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
	if decoder.Decode(new(any)) != io.EOF {
		return fixture, 0, fmt.Errorf("expected one legal audiobook fixture document")
	}
	if fixture.APIVersion != "homelab.media-stack/legal-audiobook/v1alpha1" || fixture.Kind != "LegalAudiobookFixture" {
		return fixture, 0, fmt.Errorf("unsupported legal audiobook fixture schema")
	}
	spec := fixture.Spec
	seen := map[string]bool{}
	for _, work := range []bookWork{spec.Playable, spec.Missing, spec.Ambiguous} {
		if !openLibraryWorkID.MatchString(work.WorkID) || strings.TrimSpace(work.Title) == "" || strings.TrimSpace(work.Author) == "" || seen[work.WorkID] {
			return fixture, 0, fmt.Errorf("provide three distinct Open Library works with titles and authors")
		}
		seen[work.WorkID] = true
	}
	duration, err := time.ParseDuration(spec.Timeout)
	if err != nil || duration <= 0 || duration > 30*time.Minute || strings.TrimSpace(spec.Username) == "" ||
		strings.EqualFold(spec.Username, "household") || !torrentInfoHash.MatchString(spec.InfoHash) || spec.ReleaseTitle == "" || spec.SourceLog == "" {
		return fixture, 0, fmt.Errorf("provide a regular Shelfarr account, release title, v1 info hash, source log, and timeout up to 30m")
	}
	if len(spec.AmbiguousInfoHashes) != 0 {
		if len(spec.AmbiguousInfoHashes) != 2 || strings.EqualFold(spec.AmbiguousInfoHashes[0], spec.AmbiguousInfoHashes[1]) {
			return fixture, 0, fmt.Errorf("provide two distinct ambiguous torrent hashes")
		}
		for _, hash := range spec.AmbiguousInfoHashes {
			if !torrentInfoHash.MatchString(hash) || strings.EqualFold(hash, spec.InfoHash) {
				return fixture, 0, fmt.Errorf("invalid ambiguous torrent hash")
			}
		}
	}
	return fixture, duration, nil
}

func verifyLegalAudiobook(ctx context.Context, declared config.MediaStack, request VerifyRequest, secrets environmentSecrets, report *VerifyReport) {
	fixture, timeout, err := loadLegalAudiobookFixture(request.legalAudiobookFixturePath)
	if err != nil {
		report.add("VERIFY_AUDIOBOOK_FIXTURE_INVALID", "legal audiobook fixture", err.Error(), false)
		return
	}
	spec := fixture.Spec
	if strings.EqualFold(spec.Username, secrets.BookUsername) {
		report.add("VERIFY_AUDIOBOOK_FIXTURE_INVALID", "ordinary Shelfarr fixture account", "Use an account distinct from the configured book administrator.", false)
		return
	}
	sourceLog := spec.SourceLog
	if !filepath.IsAbs(sourceLog) {
		sourceLog = filepath.Join(filepath.Dir(request.legalAudiobookFixturePath), sourceLog)
	}
	env := declared.Spec.Environments[request.plan.environment]
	base := func(port int) string {
		return "http://" + environmentAddress(declared.Spec.Defaults.LANBindAddress, port)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	torrents := qbittorrent.New(base(env.Ports.QBittorrent), client)
	if err := torrents.Login(ctx, secrets.QBittorrent.Username, secrets.QBittorrent.Password); err != nil {
		report.add("VERIFY_AUDIOBOOK_ACQUISITION_FAILED", "qBittorrent authentication", err.Error(), false)
		return
	}
	present, err := torrents.ContainsTorrent(ctx, spec.InfoHash)
	if err != nil {
		report.add("VERIFY_AUDIOBOOK_ACQUISITION_FAILED", "qBittorrent fixture lookup", err.Error(), false)
		return
	}
	if present {
		report.add("VERIFY_AUDIOBOOK_FIXTURE_NOT_FRESH", "fresh audiobook torrent", "Use a disposable Staging project without the fixture torrent.", false)
		return
	}
	shelf := shelfarr.New(base(env.Ports.Shelfarr), client, secrets.BookUsername)
	operator := shelfarr.New(base(env.Ports.Shelfarr), client, secrets.BookUsername)
	if err := operator.AdministratorSession(ctx, secrets.Jellyfin.Password); err != nil {
		report.add("VERIFY_AUDIOBOOK_REQUEST_FAILED", "Shelfarr operator session", err.Error(), false)
		return
	}
	readerPassword := secrets.Jellyfin.Password
	if request.rehearsal != nil {
		readerPassword = request.rehearsal.readerPassword
	}
	noAmbiguousDispatch := func() bool {
		for _, hash := range spec.AmbiguousInfoHashes {
			present, err := torrents.ContainsTorrent(ctx, hash)
			if err != nil || present {
				report.add("VERIFY_AUDIOBOOK_AMBIGUOUS_DISPATCH_FAILED", "absence of ambiguous torrent hashes in qBittorrent", "Inspect the controlled source and Shelfarr automatic selection.", false)
				return false
			}
		}
		return true
	}
	var playableRequest string
	for _, check := range []struct {
		work    bookWork
		results int
		notice  string
		code    string
		subject string
	}{
		{spec.Missing, 0, "Next retry", "VERIFY_AUDIOBOOK_RETRY", "retry scheduled for a missing audiobook release"},
		{spec.Ambiguous, 2, "Please review and select a result manually.", "VERIFY_AUDIOBOOK_REVIEW", "operator review for ambiguous audiobook matches"},
		{spec.Playable, 1, "", "VERIFY_AUDIOBOOK_REQUEST", "regular household audiobook request"},
	} {
		log, err := os.Open(sourceLog)
		if err != nil {
			report.add("VERIFY_AUDIOBOOK_SOURCE_FAILED", "controlled source query log", err.Error(), false)
			return
		}
		var path string
		var sourceMismatch bool
		err = func() error {
			defer log.Close()
			offset, err := log.Seek(0, io.SeekEnd)
			if err != nil {
				return err
			}
			path, err = shelf.RequestAudiobook(ctx, spec.Username, readerPassword, check.work.WorkID, check.work.Title, check.work.Author)
			if err != nil {
				return err
			}
			// The pinned queue's fallback runs every five minutes. Require a
			// controlled search promptly after submission.
			if err := pollBook(ctx, time.Now().Add(min(time.Minute, timeout)), func() (bool, error) {
				return observedFixtureSearch(log, offset, check.work.WorkID, check.results)
			}); err != nil {
				sourceMismatch = true
				return fmt.Errorf("controlled source did not observe the expected search: %w", err)
			}
			if check.notice == "" {
				return nil
			}
			return pollBook(ctx, time.Now().Add(timeout), func() (bool, error) {
				review, err := shelf.RequestHasNotice(ctx, path, check.notice)
				if err != nil || !review || check.results < 2 {
					return review, err
				}
				return operator.CompetingReleases(ctx, path)
			})
		}()
		if sourceMismatch {
			report.add("VERIFY_AUDIOBOOK_FIXTURE_MISMATCH", check.subject, "Check that the controlled source received a fresh search with the expected candidate count.", false)
			return
		}
		if err != nil {
			report.add(check.code+"_FAILED", check.subject, err.Error(), false)
			return
		}
		if check.work == spec.Playable {
			playableRequest = path
		}
		if check.results == 2 && !noAmbiguousDispatch() {
			return
		}
		report.add(check.code, check.subject, "", true)
	}
	deadline := time.Now().Add(timeout)
	var torrent qbittorrent.Torrent
	var files []qbittorrent.TorrentFile
	err = pollBook(ctx, deadline, func() (bool, error) {
		var complete bool
		var err error
		torrent, files, complete, err = torrents.CompletedBook(ctx, spec.ReleaseTitle, spec.InfoHash)
		return complete, err
	})
	if err != nil || filepath.Clean(torrent.SavePath) != "/data/torrents/books" || len(files) == 0 {
		report.add("VERIFY_AUDIOBOOK_ACQUISITION_FAILED", "controlled torrent in the qBittorrent books category", "Inspect the controlled Prowlarr fixture and Shelfarr request history.", false)
		return
	}
	report.add("VERIFY_AUDIOBOOK_ACQUIRED", "controlled audiobook torrent completed in the books category", "", true)

	err = pollBook(ctx, deadline, func() (bool, error) {
		return shelf.RequestCompleted(ctx, playableRequest)
	})
	if err != nil {
		report.add("VERIFY_AUDIOBOOK_IMPORT_FAILED", "Shelfarr completed audiobook import", err.Error(), false)
		return
	}

	audio := audiobookshelf.Client{URL: base(env.Ports.Audiobookshelf), HTTP: client}
	session, err := audio.OpenLibrary(ctx, audiobookshelf.Credentials{Username: secrets.Jellyfin.Username, Password: secrets.Jellyfin.Password})
	if err == nil {
		err = session.Scan(ctx)
	}
	if err != nil {
		report.add("VERIFY_AUDIOBOOK_SCAN_FAILED", "Audiobookshelf login and scan", err.Error(), false)
		return
	}
	var itemID string
	var hardlinked bool
	err = pollBook(ctx, deadline, func() (bool, error) {
		items, err := session.Items(ctx)
		if err != nil {
			return false, err
		}
		for _, summary := range items {
			if summary.Media.Metadata.Title != spec.Playable.Title || summary.IsMissing || summary.IsInvalid {
				continue
			}
			item, err := session.Item(ctx, summary.ID)
			if err != nil {
				return false, err
			}
			matched, linked, err := observeAudiobookImport(env.DataRoot, torrent, files, item)
			if err != nil {
				return false, err
			}
			if matched {
				itemID, hardlinked = summary.ID, linked
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		report.add("VERIFY_AUDIOBOOK_IMPORT_FAILED", "matching audiobook import and preserved torrent payload", err.Error(), false)
		return
	}
	if hardlinked {
		report.add("VERIFY_AUDIOBOOK_HARDLINKED", "torrent source and Audiobookshelf file share an inode", "", true)
	} else {
		report.audiobookWarning("VERIFY_AUDIOBOOK_HARDLINK_UNAVAILABLE", "The audiobook imported and retained its source. The filesystem does not support linking across the selected paths.")
	}
	current, _, complete, err := torrents.CompletedBook(ctx, spec.ReleaseTitle, spec.InfoHash)
	if err != nil || !complete || current.Hash != torrent.Hash || !strings.HasSuffix(current.State, "UP") || current.State == "stoppedUP" || current.State == "pausedUP" {
		report.add("VERIFY_AUDIOBOOK_SEED_FAILED", "audiobook torrent remains available to seed", "Inspect the qBittorrent books job and seeding policy.", false)
		return
	}
	report.add("VERIFY_AUDIOBOOK_SEED_AVAILABLE", "retained audiobook torrent remains available to seed", "", true)
	if err := session.Play(ctx, itemID); err != nil {
		report.add("VERIFY_AUDIOBOOK_PLAYBACK_FAILED", "Audiobookshelf playback", err.Error(), false)
		return
	}
	report.add("VERIFY_AUDIOBOOK_PLAYABLE", "Audiobookshelf serves audio for the imported title", "", true)
	if len(spec.AmbiguousInfoHashes) > 0 && noAmbiguousDispatch() {
		report.add("VERIFY_AUDIOBOOK_AMBIGUOUS_HELD", "both ambiguous torrent hashes remain absent from qBittorrent", "", true)
	}
}

func observedFixtureSearch(log *os.File, offset int64, workID string, results int) (bool, error) {
	if _, err := log.Seek(offset, io.SeekStart); err != nil {
		return false, err
	}
	lines := bufio.NewScanner(log)
	for lines.Scan() {
		var receipt struct {
			WorkID  string `json:"workId"`
			Results *int   `json:"results"`
		}
		if err := json.Unmarshal(lines.Bytes(), &receipt); err == nil && receipt.WorkID == workID && receipt.Results != nil {
			if *receipt.Results != results {
				return false, fmt.Errorf("the controlled source returned an unexpected candidate count")
			}
			return true, nil
		}
	}
	return false, lines.Err()
}

func pollBook(ctx context.Context, deadline time.Time, observe func() (bool, error)) error {
	for {
		matched, err := observe()
		if matched || err != nil {
			return err
		}
		if !time.Now().Before(deadline) || !waitForMediaPoll(ctx, deadline) {
			return fmt.Errorf("expected book evidence did not appear before the fixture deadline")
		}
	}
}

// The controlled torrent carries one audio file. Verify the payload and the
// library track together so an unrelated existing title cannot satisfy the proof.
func observeAudiobookImport(root string, torrent qbittorrent.Torrent, files []qbittorrent.TorrentFile, item audiobookshelf.Item) (matched, linked bool, err error) {
	if len(files) != 1 || len(item.Media.AudioFiles) != 1 || files[0].Progress < 1 {
		return false, false, nil
	}
	source, err := dataHostPath(root, filepath.ToSlash(filepath.Join(torrent.SavePath, files[0].Name)))
	if err != nil || !strings.HasPrefix(source, filepath.Join(root, "torrents/books")+string(filepath.Separator)) {
		return false, false, fmt.Errorf("torrent file falls outside the books category directory")
	}
	remote := item.Media.AudioFiles[0].Metadata.Path
	relative, ok := strings.CutPrefix(remote, "/audiobooks/")
	if !ok {
		return false, false, fmt.Errorf("Audiobookshelf track falls outside the Audiobooks library")
	}
	destination, err := dataHostPath(root, "/data/books/audiobooks/"+relative)
	if err != nil || !strings.HasPrefix(destination, filepath.Join(root, "books/audiobooks")+string(filepath.Separator)) {
		return false, false, fmt.Errorf("Audiobookshelf track falls outside the Audiobooks library")
	}
	for _, path := range []string{source, destination} {
		if err := checkDestroyAncestors(path); err != nil {
			return false, false, fmt.Errorf("check audiobook filesystem boundary: %w", err)
		}
	}
	sourceInfo, err := os.Stat(source)
	if err != nil || !sourceInfo.Mode().IsRegular() || sourceInfo.Size() != files[0].Size || sourceInfo.Size() == 0 {
		return false, false, fmt.Errorf("completed torrent source file is missing or incomplete")
	}
	destInfo, err := os.Stat(destination)
	if err != nil || !destInfo.Mode().IsRegular() || destInfo.Size() != sourceInfo.Size() {
		return false, false, nil
	}
	if os.SameFile(sourceInfo, destInfo) {
		return true, true, nil
	}
	dir, err := os.MkdirTemp(filepath.Dir(destination), ".media-stack-link-check-*")
	if err != nil {
		return false, false, fmt.Errorf("probe audiobook hardlink support: %w", err)
	}
	defer os.RemoveAll(dir)
	err = os.Link(source, filepath.Join(dir, "probe"))
	switch {
	case err == nil:
		return false, false, fmt.Errorf("Shelfarr copied the track even though the filesystem supports hardlinks")
	case errors.Is(err, syscall.EXDEV), errors.Is(err, syscall.EOPNOTSUPP):
		sourceDigest, err := bookDigest(source)
		if err != nil {
			return false, false, err
		}
		destDigest, err := bookDigest(destination)
		return sourceDigest == destDigest, false, err
	default:
		return false, false, fmt.Errorf("probe audiobook hardlink support: %w", err)
	}
}

func bookDigest(path string) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return digest, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return digest, err
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func (report *VerifyReport) audiobookWarning(code, explanation string) {
	report.Diagnostics = append(report.Diagnostics, Diagnostic{Code: code, Status: "warn", Severity: "warning",
		Environment: report.Environment, Subject: "audiobook verification", Explanation: explanation, Retryable: true})
}

func probeBookSource(ctx context.Context, report *VerifyReport, codePrefix, kind, mediaType string) {
	query := url.Values{"q": {`format:("Archive BitTorrent") AND mediatype:` + mediaType}, "rows": {"1"}, "output": {"json"}}
	output, err := exec.CommandContext(ctx, "curl", "--fail", "--silent", "--max-time", "10", "--max-filesize", "1048576",
		"https://archive.org/advancedsearch.php?"+query.Encode()).Output()
	var search struct {
		Response *struct{ NumFound *int }
	}
	if err == nil && json.Unmarshal(output, &search) == nil && search.Response != nil && search.Response.NumFound != nil {
		report.add(codePrefix+"_REACHABLE", "Internet Archive "+kind+" torrent search endpoint", "", true)
		return
	}
	report.Diagnostics = append(report.Diagnostics, Diagnostic{Code: codePrefix + "_UNAVAILABLE", Status: "warn", Severity: "warning",
		Environment: report.Environment, Subject: kind + " verification",
		Explanation: "Internet Archive search is unavailable. The controlled " + kind + " proof uses its own source.", Retryable: true})
}
