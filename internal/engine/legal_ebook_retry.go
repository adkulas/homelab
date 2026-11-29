package engine

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/adkulas/homelab/internal/config"
)

type ebookHandoffObstruction struct {
	path string
	info os.FileInfo
}

func obstructFixtureHandoff(ebooks, digest string) (*ebookHandoffObstruction, error) {
	path := filepath.Join(ebooks, "inbox", "shelfarr-"+digest+".epub")
	if err := checkDestroyAncestors(path); err != nil {
		return nil, err
	}
	if err := os.Mkdir(path, 0750); err != nil {
		return nil, fmt.Errorf("need an unused fixture inbox name in disposable Staging: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	return &ebookHandoffObstruction{path: path, info: info}, nil
}

func (o *ebookHandoffObstruction) clear() error {
	if o.info == nil {
		return nil
	}
	info, err := os.Lstat(o.path)
	if err != nil || !os.SameFile(o.info, info) {
		return fmt.Errorf("fixture inbox obstruction changed at %s; inspect the path", o.path)
	}
	if err := os.Remove(o.path); err != nil {
		return err
	}
	o.info = nil
	return nil
}

func ebookIntakeLogs(ctx context.Context, plan Plan, since time.Time) (string, error) {
	output, err := runDockerCompose(ctx, plan, "logs", "--no-color", "--since", since.UTC().Format(time.RFC3339Nano), "calibre-web")
	if err != nil {
		return "", fmt.Errorf("read the selected Calibre-Web service logs")
	}
	return string(output), nil
}

type ebookRecovery struct {
	plan              Plan
	catalog           calibreEbookCatalog
	title, ready, sha string
	inboxCopy         string
}

func (r ebookRecovery) observeBlocked(ctx context.Context, since time.Time) error {
	deadline, _ := ctx.Deadline()
	if err := pollBook(ctx, deadline, func() (bool, error) {
		logs, err := ebookIntakeLogs(ctx, r.plan, since)
		if err != nil {
			return false, err
		}
		for _, line := range strings.Split(logs, "\n") {
			if strings.Contains(line, "ebook intake failed ["+r.sha+"]") &&
				strings.Contains(line, "inbox destination already exists") &&
				strings.Contains(line, "Kept the ready source") {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		return fmt.Errorf("Calibre-Web did not report the fixture inbox collision: %w", err)
	}
	if !matchingEpub(r.ready, r.sha) {
		return fmt.Errorf("ready EPUB is missing or changed during the blocked import")
	}
	empty, err := waitForBookService(ctx, "Calibre-Web catalog", func(ctx context.Context) (bool, error) {
		records, err := r.catalog.records(ctx, r.title)
		return len(records) == 0, err
	})
	if err != nil {
		return err
	}
	if !empty {
		return fmt.Errorf("Calibre-Web already shows a record while the handoff is blocked")
	}
	return nil
}

func replayFixtureInbox(ctx context.Context, plan Plan, source, inboxCopy string) (err error) {
	if _, err := runDockerCompose(ctx, plan, "stop", "calibre-web"); err != nil {
		return fmt.Errorf("stop disposable Calibre-Web to stage the interrupted-ingest fixture")
	}
	defer func() {
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, startErr := runDockerCompose(recovery, plan, "start", "calibre-web"); startErr != nil && err == nil {
			err = fmt.Errorf("start Calibre-Web with the interrupted-ingest fixture")
		}
	}()

	// Model a stop after Calibre committed the record and before its watcher
	// removed the inbox copy. The watcher is stopped until the copy is closed.
	if err := checkDestroyAncestors(inboxCopy); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(inboxCopy, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(inboxCopy)
		return fmt.Errorf("stage the complete interrupted-ingest fixture")
	}
	return nil
}

func (r ebookRecovery) verifyReprocessing(ctx context.Context, defaults config.Defaults, id string, since time.Time) error {
	deadline, _ := ctx.Deadline()
	if err := pollBook(ctx, deadline, func() (bool, error) {
		_, err := os.Lstat(r.inboxCopy)
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, err
	}); err != nil {
		return fmt.Errorf("Calibre-Web did not remove the initial inbox copy: %w", err)
	}
	user := fmt.Sprintf("%d:%d", defaults.RuntimeUID, defaults.RuntimeGID)
	marker := fmt.Sprintf("/tmp/cwa_ingest_processing/%x.processing", sha256.Sum256([]byte("/cwa-book-ingest/"+filepath.Base(r.inboxCopy))))
	// Leave the marker that the pinned watcher would keep if stopped in flight.
	if err := pollBook(ctx, deadline, func() (bool, error) {
		_, err := runDockerCompose(ctx, r.plan, "exec", "-T", "--user", user, "calibre-web",
			"sh", "-ec", "set -C; : > \"$1\"", "probe", marker)
		return err == nil, nil
	}); err != nil {
		return fmt.Errorf("stage the canceled Calibre processing marker: %w", err)
	}
	restarted := time.Now()
	if err := replayFixtureInbox(ctx, r.plan, r.ready, r.inboxCopy); err != nil {
		return err
	}
	if _, err := waitForBookService(ctx, "Calibre-Web catalog", func(ctx context.Context) (bool, error) {
		_, err := r.catalog.records(ctx, r.title)
		return true, err
	}); err != nil {
		return err
	}
	if err := pollBook(ctx, deadline, func() (bool, error) {
		_, err := os.Lstat(r.inboxCopy)
		if !os.IsNotExist(err) {
			return false, err
		}
		logs, err := ebookIntakeLogs(ctx, r.plan, restarted)
		expected := fmt.Sprintf("Added new format for book id %s: %s", id, filepath.Base(r.inboxCopy))
		return strings.Contains(logs, expected), err
	}); err != nil {
		return fmt.Errorf("Calibre-Web did not reattach the original EPUB to the same record during startup recovery: %w", err)
	}
	for range 2 {
		out, err := runDockerCompose(ctx, r.plan, "exec", "-T", "--user", user, "calibre-web",
			"/lsiopy/bin/python", "/media-stack/import-ebook", "--scan", "/media-stack/ebooks")
		if err != nil || strings.Contains(string(out), "ebook intake failed") || strings.Contains(string(out), "ebook intake published") {
			return fmt.Errorf("a repeated intake pass failed or published another copy")
		}
	}
	logs, err := ebookIntakeLogs(ctx, r.plan, since)
	if err != nil {
		return err
	}
	if strings.Count(logs, "ebook intake published ["+r.sha+"]") != 1 {
		return fmt.Errorf("expected exactly one successful handoff in Calibre-Web logs")
	}
	records, err := r.catalog.records(ctx, r.title)
	if err != nil {
		return err
	}
	if len(records) != 1 || records[0].id != id || !records[0].complete() {
		return fmt.Errorf("Calibre-Web did not retain the same single record with both formats")
	}
	_, err = r.catalog.verifyDownloads(ctx, records[0], r.sha)
	return err
}
