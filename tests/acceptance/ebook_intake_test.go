package acceptance_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEbookIntakeKeepsSourceAndResumesHandoffAfterRestart(t *testing.T) {
	ebooks := t.TempDir()
	inbox := filepath.Join(ebooks, "inbox")
	ready := filepath.Join(ebooks, "ready", "Fixture Author", "Fixture Book")
	for _, dir := range []string{inbox, ready} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(repositoryRoot(t), "services/media/import-ebook")
	scan := func() string {
		t.Helper()
		output, err := exec.Command(script, "--scan", ebooks).CombinedOutput()
		if err != nil {
			t.Fatalf("scan failed: %v\n%s", err, output)
		}
		return string(output)
	}

	data := []byte("book bytes from a completed acquisition")
	torrent := filepath.Join(t.TempDir(), "torrent.epub")
	writeFile(t, torrent, data, 0640)
	source := filepath.Join(ready, "Fixture Book.epub")
	if err := os.Link(torrent, source); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(inbox, fmt.Sprintf("shelfarr-%x.epub", sha256.Sum256(data)))
	if err := os.Mkdir(target, 0750); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if output := scan(); !strings.Contains(output, "inbox destination already exists") ||
			!strings.Contains(output, "Fixture Book.epub") {
			t.Fatalf("expected actionable failure with the ready path, got %q", output)
		}
		if string(readFile(t, source)) != string(data) {
			t.Fatal("ready source changed during failed publication")
		}
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}

	scan()
	published, err := os.Stat(target)
	if err != nil || string(readFile(t, target)) != string(data) {
		t.Fatalf("expected the complete EPUB after correction: %v", err)
	}
	retained, err := os.Stat(source)
	if err != nil || os.SameFile(published, retained) {
		t.Fatal("Calibre inbox must receive a separate copy")
	}
	scan()
	unchanged, err := os.Stat(target)
	if err != nil || !os.SameFile(published, unchanged) {
		t.Fatal("reprocessing replaced the queued copy")
	}

	// Calibre consumes the inbox copy. New scans run in separate processes,
	// including after a restart between publication and catalog observation.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		scan()
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Fatalf("reprocessing republished a consumed EPUB: %v", err)
		}
	}
	// An explicit operator retry can exercise the same Calibre ingest ID.
	if output, err := exec.Command(script, "--retry", source).CombinedOutput(); err != nil {
		t.Fatalf("queue retry: %v\n%s", err, output)
	}
	scan()
	if string(readFile(t, target)) != string(data) {
		t.Fatal("retry must publish the retained bytes under the same managed name")
	}
	if string(readFile(t, source)) != string(data) || string(readFile(t, torrent)) != string(data) {
		t.Fatal("ready and torrent files must survive the handoff")
	}
}
