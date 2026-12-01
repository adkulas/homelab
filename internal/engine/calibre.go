package engine

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/adkulas/homelab/internal/config"
	"github.com/adkulas/homelab/internal/contractmodel"
)

//go:embed calibre_setup.py
var calibreSetup string

func calibreUsername(username string) string {
	if username == "" {
		return "admin"
	}
	return username
}

func prepareCalibreWeb(ctx context.Context, plan Plan, env config.Environment, defaults config.Defaults, username, password string) error {
	if password == "" {
		return fmt.Errorf("Calibre-Web requires the selected Environment household password")
	}
	if err := provisionDataLayout(env.DataRoot, defaults.RuntimeUID, defaults.RuntimeGID); err != nil {
		return err
	}
	// Compose normally consumes stdin. Use a private plan file so the bootstrap
	// container receives the household credentials on stdin before publishing its port.
	f, err := os.CreateTemp("", "calibre-compose-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(plan.Compose())
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	args := []string{"compose"}
	if plan.rehearsal != nil {
		args = append(args, "--env-file", "/dev/null", "--project-name", plan.rehearsal.Project)
	}
	args = append(args, "-f", f.Name(), "run", "--rm", "--no-deps", "-T", "--entrypoint", "/lsiopy/bin/python", "calibre-web", "-c", calibreSetup)
	cmd := exec.CommandContext(ctx, "docker", args...)
	if plan.rehearsal != nil {
		cmd = plan.rehearsal.Daemon.command(ctx, args...)
	}
	credentials, err := json.Marshal(map[string]string{"username": calibreUsername(username), "password": password})
	if err != nil {
		return fmt.Errorf("encode Calibre-Web household credentials: %w", err)
	}
	cmd.Stdin = strings.NewReader(string(credentials))
	output, err := cmd.Output()
	status := strings.TrimSpace(string(output))
	restart := strings.HasSuffix(status, "calibre-ready-restart")
	if err != nil || (!restart && !strings.HasSuffix(status, "calibre-ready")) {
		return fmt.Errorf("prepare Calibre-Web local login and ebook conversion in %s: bootstrap did not confirm readiness (check the pinned image and volume permissions)", env.ProjectName)
	}
	start := []string{"up", "-d", "--wait"}
	if restart {
		start = append(start, "--force-recreate")
	}
	if output, err := runDockerCompose(ctx, plan, append(start, "calibre-web")...); err != nil {
		return fmt.Errorf("start Calibre-Web: %w: %s", err, output)
	}
	if restart {
		if _, err := runDockerCompose(ctx, plan, "exec", "-T", "calibre-web", "rm", "-f", "/config/.media-stack-download-policy-restart"); err != nil {
			return fmt.Errorf("record Calibre-Web download policy restart: %w", err)
		}
	}
	return nil
}

func observeCalibrePolicy(ctx context.Context, plan Plan) error {
	output, err := runDockerCompose(ctx, plan, "exec", "-T", "calibre-web", "/lsiopy/bin/python", "-c", calibreSetup, "observe")
	if err == nil {
		switch strings.TrimSpace(string(output)) {
		case "calibre-ready":
			return nil
		case "drift":
			return errPlannedMutation
		}
	}
	return fmt.Errorf("cannot read Calibre-Web conversion settings")
}

func CalibreWebConfigurationContract() []contractmodel.Setting {
	return []contractmodel.Setting{
		contractmodel.SensitiveDerived("household.username", "Household administrator username", "selected Stack Instance Environment SOPS document#bookAdmin.username", "Apply uses the configured username for the local administrator and renames the original admin account in place. Without this field, the username is admin.", "Keep the original account available for the migration.", "initialize", "reconcile", "verify"),
		contractmodel.SensitiveDerived("household.password", "Initial household password", "selected Stack Instance Environment SOPS document#jellyfin.password", "The initial local account uses this Environment's existing household password.", "After initialization, manage accounts and password changes in Calibre-Web.", "initialize"),
		contractmodel.Fixed("conversion.target", "Conversion target", "azw3", "Convert incoming EPUBs automatically and retain the EPUB on the same record.", "reconcile"),
		contractmodel.Fixed("downloads.embed-metadata", "Embed metadata in downloads", false, "Calibre-Web serves the stored formats directly so the retained EPUB downloads with its original bytes.", "reconcile"),
		contractmodel.Fixed("conversion.retain", "Retained original format", "epub", "Keep the original EPUB attached to its converted book.", "reconcile"),
		contractmodel.Derived("library.path", "Calibre library", "spec.environments.<environment>.dataRoot + /books/calibre", "Calibre owns /calibre-library, including metadata.db and all book files. Storage backup preserves the directory as a unit.", "render", "preserve"),
		contractmodel.Derived("intake.path", "Watched ebook inbox", "spec.environments.<environment>.dataRoot + /books/ebooks/inbox", "Calibre watches /cwa-book-ingest. The intake publishes complete copies from ready and retains their original sources.", "render"),
		contractmodel.Derived("intake.ready", "Ready ebook source", "spec.environments.<environment>.dataRoot + /books/ebooks/ready", "Calibre intake automatically publishes completed Shelfarr EPUBs under author/title. The owned EPUB command publishes files saved directly in ready.", "render"),
		contractmodel.Derived("intake.receipts", "Ebook intake receipts", "spec.environments.<environment>.dataRoot + /books/ebooks/.intake", "Durable handoff receipts and a Calibre record identifier let the same EPUB recover without an extra record.", "render", "preserve"),
	}
}
