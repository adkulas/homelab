package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/adkulas/homelab/internal/engine"
	"github.com/adkulas/homelab/internal/storageprobe"
)

const usage = `Operational commands require --site NAME --instance NAME (or an explicit standalone --config PATH).
usage:
  media-stack migrate-secrets --site name --instance name --legacy-config path
  media-stack config describe [--service name] [--output human|json]
  media-stack init --environment production|staging [--config path] --non-interactive --answers path
  media-stack doctor --environment production|staging [--config path] [--output human|json]
  media-stack plan --environment production|staging [--config path]
  media-stack apply --environment production|staging [--config path]
  media-stack upgrade preflight|evidence --site name --instance name --environment staging|production --hostname name --commit SHA [options]
  media-stack promote --environment production [--config path] [--upgrade-evidence path | --verification path --backup path] [--jellyfin-refresh-evidence path] [--output human|json]
  media-stack destroy --environment production|staging [--config path] --plan path [--volumes] [--downloads] [--media] [--secrets] [--resume journal] [--output human|json]
  media-stack destroy --environment production|staging [--config path] --execute path --confirm SHA256 [--target identity] [--acknowledge-loss token] [--output human|json]
  media-stack backup --environment production|staging [--config path] [--label text] [--protect] [--now RFC3339] [--output human|json]
  media-stack restore --environment production|staging --backup path [--config path] [--confirm] [--as-restore-drill] [--credentials path] [--output human|json]
  media-stack restore --environment staging --as-restore-drill --credentials path --confirm-integrations [--config path] [--output human|json]
  media-stack verify --environment production|staging [--config path] --suite full|promotion|companions [--legal-fixture path] [--legal-series-fixture path] [--legal-audiobook-fixture path] [--legal-ebook-fixture path] [--recovery-fixture path] [--output human|json]
  media-stack rehearsal preflight|live --site name --instance name --scenario audiobook|ebook
  media-stack test [--run pattern]`

type operationalFailure struct {
	cause error
}

func (failure operationalFailure) Error() string {
	if failure.cause != nil {
		return failure.cause.Error()
	}
	return "one or more prerequisite checks failed"
}

func (failure operationalFailure) Unwrap() error { return failure.cause }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var operational operationalFailure
		if errors.As(err, &operational) {
			os.Exit(1)
		}
		os.Exit(64)
	}
}

func run(ctx context.Context, arguments []string) error {
	if len(arguments) == 0 {
		return fmt.Errorf("%s", usage)
	}
	switch arguments[0] {
	case "migrate-secrets":
		return runMigrateSecrets(ctx, arguments[1:])
	case "config":
		return runConfig(arguments[1:])
	case "init":
		return runInit(ctx, arguments[1:])
	case "doctor":
		return runDoctor(ctx, arguments[1:])
	case "plan":
		return runPlan(ctx, arguments[1:])
	case "apply":
		return runApply(ctx, arguments[1:])
	case "upgrade":
		return runUpgrade(ctx, arguments[1:])
	case "promote":
		return runPromote(ctx, arguments[1:])
	case "destroy":
		return runDestroy(ctx, arguments[1:])
	case "backup":
		return runBackup(ctx, arguments[1:])
	case "restore":
		return runRestore(ctx, arguments[1:])
	case "rehearsal":
		return runRehearsal(ctx, arguments[1:])
	case "verify":
		return runVerify(ctx, arguments[1:])
	case "test":
		return runTest(arguments[1:])
	case "__boot-recover":
		if len(arguments) != 2 {
			return fmt.Errorf("expected recovery manifest")
		}
		return engine.RecoverBoot(ctx, arguments[1])
	case "__storage-probe":
		return runStorageProbe(arguments[1:])
	default:
		return fmt.Errorf("%s", usage)
	}
}

func runVerify(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	environmentName := flags.String("environment", "", "Production or Staging Environment")
	configPath := flags.String("config", "", "Explicit standalone Declared Configuration path")
	selection := deploymentFlags(flags)
	suite := flags.String("suite", "full", "verification suite")
	output := flags.String("output", "human", "human or json")
	legalFixture := flags.String("legal-fixture", "", "legal movie fixture for Promotion verification")
	legalSeriesFixture := flags.String("legal-series-fixture", "", "legal series fixture for Promotion verification")
	legalAudiobookFixture := flags.String("legal-audiobook-fixture", "", "controlled legal audiobook fixture for Staging Promotion verification")
	legalEbookFixture := flags.String("legal-ebook-fixture", "", "controlled legal ebook fixture for Staging Promotion verification")
	recoveryFixture := flags.String("recovery-fixture", "", "disposable legal series recovery observation fixture")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *environmentName == "" {
		return fmt.Errorf("environment is required\n%s", usage)
	}
	if *environmentName == "production" && (*suite != "companions" || *recoveryFixture != "") {
		if *suite == "promotion" {
			return fmt.Errorf("Promotion verification is disruptive and requires the Staging Environment")
		}
		return fmt.Errorf("full verification is disruptive and requires the Staging Environment")
	}
	if *suite != "full" && *suite != "promotion" && *suite != "companions" {
		return fmt.Errorf("suite must be full, promotion, or companions")
	}
	if *legalAudiobookFixture != "" && (*suite != "promotion" || *environmentName != "staging") {
		return fmt.Errorf("audiobook verification requires --suite promotion and the Staging Environment")
	}
	if *legalEbookFixture != "" && (*suite != "promotion" || *environmentName != "staging") {
		return fmt.Errorf("ebook verification requires --suite promotion and the Staging Environment")
	}
	if *suite == "promotion" && *legalEbookFixture == "" && *legalAudiobookFixture == "" && *legalFixture == "" && *legalSeriesFixture == "" && *recoveryFixture == "" {
		return fmt.Errorf("Promotion verification requires --legal-fixture, --legal-series-fixture, --legal-audiobook-fixture, --legal-ebook-fixture, or --recovery-fixture")
	}
	if *output != "human" && *output != "json" {
		return fmt.Errorf("output must be human or json")
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("locate working directory: %w", err)
	}
	deployment, err := selection.resolve(ctx, workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request, err := engine.NewVerifyRequest(workingDirectory, *environmentName, *configPath, *suite, *legalFixture, *legalSeriesFixture, *recoveryFixture)
	if err != nil {
		return err
	}
	request = request.WithDeployment(deployment).WithAudiobookFixture(*legalAudiobookFixture).WithEbookFixture(*legalEbookFixture)
	report, err := engine.New().Verify(ctx, request)
	if err != nil {
		return operationalFailure{cause: err}
	}
	if *output == "json" {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(report); err != nil {
			return err
		}
	} else {
		for _, diagnostic := range report.Diagnostics {
			fmt.Fprintf(os.Stdout, "%s %-5s %s", diagnostic.Code, diagnostic.Status, diagnostic.Explanation)
			if diagnostic.Status == "fail" {
				fmt.Fprintf(os.Stdout, "; remedy: %s", diagnostic.Remedy)
			}
			fmt.Fprintln(os.Stdout)
		}
	}
	if report.Failed() {
		return operationalFailure{}
	}
	return nil
}

func runBackup(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	environmentName := flags.String("environment", "", "Production or Staging Environment")
	configPath := flags.String("config", "", "Explicit standalone Declared Configuration path")
	selection := deploymentFlags(flags)
	label := flags.String("label", "", "optional backup label")
	calibreLibrary := flags.Bool("include-calibre-library", false, "capture the complete Calibre library for storage recovery")
	protect := flags.Bool("protect", false, "protect backup from retention")
	nowValue := flags.String("now", "", "backup and retention time in RFC3339")
	output := flags.String("output", "human", "human or json")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *environmentName == "" {
		return fmt.Errorf("environment is required\n%s", usage)
	}
	if *output != "human" && *output != "json" {
		return fmt.Errorf("output must be human or json")
	}
	var now time.Time
	if *nowValue != "" {
		parsedNow, parseErr := time.Parse(time.RFC3339, *nowValue)
		if parseErr != nil {
			return fmt.Errorf("now must be RFC3339: %w", parseErr)
		}
		now = parsedNow
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("locate working directory: %w", err)
	}
	deployment, err := selection.resolve(ctx, workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request, err := engine.NewBackupRequest(workingDirectory, *environmentName, *configPath, *label, *protect, now)
	if err != nil {
		return err
	}
	request = request.WithDeployment(deployment)
	report, err := engine.New().Backup(ctx, request.WithCalibreLibrary(*calibreLibrary))
	if err != nil {
		return operationalFailure{cause: err}
	}
	if *output == "json" {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(report)
	}
	fmt.Fprintf(os.Stdout, "Created verified %s backup at %s covering %d mutable service volumes in the %s Environment.\n", report.ProjectName, report.ManifestPath, len(report.Services), report.Environment)
	return nil
}

func runRestore(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	environmentName := flags.String("environment", "", "Production or Staging Environment")
	configPath := flags.String("config", "", "Explicit standalone Declared Configuration path")
	selection := deploymentFlags(flags)
	backupPath := flags.String("backup", "", "backup manifest path")
	confirm := flags.Bool("confirm", false, "confirm the restore preview")
	asRestoreDrill := flags.Bool("as-restore-drill", false, "permit production-to-staging drill restores")
	credentialsPath := flags.String("credentials", "", "restore drill credentials override")
	confirmIntegrations := flags.Bool("confirm-integrations", false, "allow the next apply to reconnect Restore Drill integrations")
	output := flags.String("output", "human", "human or json")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *environmentName == "" {
		return fmt.Errorf("environment is required\n%s", usage)
	}
	if *backupPath == "" && !*confirmIntegrations {
		return fmt.Errorf("backup is required\n%s", usage)
	}
	if *output != "human" && *output != "json" {
		return fmt.Errorf("output must be human or json")
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("locate working directory: %w", err)
	}
	deployment, err := selection.resolve(ctx, workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request, err := engine.NewRestoreRequest(workingDirectory, *environmentName, *configPath, *backupPath, *credentialsPath, *confirm, *asRestoreDrill, *confirmIntegrations)
	if err != nil {
		return err
	}
	request = request.WithDeployment(deployment)
	report, err := engine.New().Restore(ctx, request)
	writeReport := func() error {
		if *output != "json" {
			fmt.Fprintln(os.Stdout, report.HumanSummary())
			return nil
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(report)
	}
	if errors.Is(err, engine.ErrRestoreConfirmationRequired) {
		if writeErr := writeReport(); writeErr != nil {
			return writeErr
		}
	}
	if err != nil {
		return operationalFailure{cause: err}
	}
	return writeReport()
}

func runTest(arguments []string) error {
	flags := flag.NewFlagSet("test", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	runPattern := flags.String("run", "", "optional go test -run pattern")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	testArgs := []string{"test", "./..."}
	if *runPattern != "" {
		testArgs = append(testArgs, "-run", *runPattern)
	}
	command := exec.Command("go", testArgs...)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	command.Stdin = os.Stdin
	return command.Run()
}

func runApply(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("apply", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	environmentName := flags.String("environment", "", "Production or Staging Environment")
	configPath := flags.String("config", "", "Explicit standalone Declared Configuration path")
	selection := deploymentFlags(flags)
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *environmentName == "" {
		return fmt.Errorf("environment is required\n%s", usage)
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("locate working directory: %w", err)
	}
	deployment, err := selection.resolve(ctx, workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request, err := engine.NewApplyRequest(workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request = request.WithDeployment(deployment)
	report, err := engine.New().Apply(ctx, request)
	if err != nil {
		return operationalFailure{cause: err}
	}
	fmt.Fprintf(os.Stdout, "Applied the pinned Movie Library policy through Profilarr in the %s Environment.\n", report.Environment)
	fmt.Fprintf(os.Stdout, "Applied the pinned Series Library policy through Profilarr in the %s Environment.\n", report.Environment)
	fmt.Fprintf(os.Stdout, "Reconciled authenticated Jellyfin Movie Library playback with destructive deletion disabled in the %s Environment.\n", report.Environment)
	return nil
}

func runPromote(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("promote", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	environmentName := flags.String("environment", "", "Production Environment")
	configPath := flags.String("config", "", "Explicit standalone Declared Configuration path")
	selection := deploymentFlags(flags)
	upgradePath := flags.String("upgrade-evidence", "", "Staging upgrade evidence manifest")
	verificationPath := flags.String("verification", "", "verification artifact path")
	backupPath := flags.String("backup", "", "backup manifest path")
	refreshEvidencePath := flags.String("jellyfin-refresh-evidence", "", "Staging Jellyfin refresh evidence path")
	output := flags.String("output", "human", "human or json")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *environmentName == "" {
		return fmt.Errorf("environment is required\n%s", usage)
	}
	if *environmentName != "production" {
		return fmt.Errorf("promotion requires the production Environment")
	}
	if *upgradePath == "" && (*verificationPath == "" || *backupPath == "") {
		return fmt.Errorf("promotion requires --upgrade-evidence or both --verification and --backup")
	}
	if *upgradePath != "" && (*verificationPath != "" || *backupPath != "" || *configPath != "") {
		return fmt.Errorf("--upgrade-evidence requires Site selection and supplies the verification and backup paths")
	}
	if *output != "human" && *output != "json" {
		return fmt.Errorf("output must be human or json")
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("locate working directory: %w", err)
	}
	deployment, err := selection.resolve(ctx, workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	if *upgradePath != "" {
		var attachedRefresh string
		*verificationPath, *backupPath, attachedRefresh, err = upgradePromotionPaths(ctx, *upgradePath, workingDirectory, *selection.site, *selection.instance, deployment.HostName)
		if err != nil {
			return operationalFailure{cause: err}
		}
		if attachedRefresh != "" {
			if *refreshEvidencePath != "" {
				return fmt.Errorf("the upgrade manifest already supplies Jellyfin refresh evidence")
			}
			*refreshEvidencePath = attachedRefresh
		}
	}
	request, err := engine.NewPromoteRequest(workingDirectory, *environmentName, *configPath, *verificationPath, *backupPath)
	if err != nil {
		return err
	}
	request = request.WithDeployment(deployment).WithJellyfinRefreshEvidence(*refreshEvidencePath)
	report, err := engine.New().Promote(ctx, request)
	if err != nil {
		return operationalFailure{cause: err}
	}
	if *output == "json" {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(report)
	}
	fmt.Fprintln(os.Stdout, report.Preview)
	return nil
}

func runStorageProbe(arguments []string) error {
	flags := flag.NewFlagSet("__storage-probe", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	source := flags.String("source", "", "source directory")
	destination := flags.String("destination", "", "destination directory")
	uid := flags.Int("uid", -1, "expected numeric UID")
	gid := flags.Int("gid", -1, "expected numeric GID")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *source == "" || *destination == "" || *uid < 0 || *gid < 0 {
		return fmt.Errorf("storage probe source, destination, uid, and gid are required")
	}
	return json.NewEncoder(os.Stdout).Encode(storageprobe.Run(*source, *destination, *uid, *gid))
}

func runDoctor(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	environmentName := flags.String("environment", "", "Production or Staging Environment")
	configPath := flags.String("config", "", "Explicit standalone Declared Configuration path")
	selection := deploymentFlags(flags)
	output := flags.String("output", "human", "human or json")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *environmentName == "" {
		return fmt.Errorf("environment is required\n%s", usage)
	}
	if *output != "human" && *output != "json" {
		return fmt.Errorf("output must be human or json")
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("locate working directory: %w", err)
	}
	deployment, err := selection.resolve(ctx, workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request, err := engine.NewDoctorRequest(workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request = request.WithDeployment(deployment)
	report, err := engine.New().Doctor(ctx, request)
	if err != nil {
		return err
	}
	if *output == "json" {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(report); err != nil {
			return err
		}
	} else {
		for _, diagnostic := range report.Diagnostics {
			fmt.Fprintf(os.Stdout, "%s %-5s %s", diagnostic.Code, diagnostic.Status, diagnostic.Explanation)
			if diagnostic.Status == "fail" {
				fmt.Fprintf(os.Stdout, "; remedy: %s", diagnostic.Remedy)
			}
			fmt.Fprintln(os.Stdout)
		}
	}
	if report.Failed() {
		return operationalFailure{}
	}
	return nil
}

func runPlan(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("plan", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	environmentName := flags.String("environment", "", "Production or Staging Environment")
	configPath := flags.String("config", "", "Explicit standalone Declared Configuration path")
	selection := deploymentFlags(flags)
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *environmentName == "" {
		return fmt.Errorf("environment is required\n%s", usage)
	}

	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("locate working directory: %w", err)
	}
	deployment, err := selection.resolve(ctx, workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request, err := engine.NewPlanRequest(workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	request = request.WithDeployment(deployment)
	plan, err := engine.New().Plan(ctx, request)
	if err != nil {
		return err
	}
	if _, err := os.Stdout.Write(engine.FormatPlanActions(engine.ObserveConfiguration(ctx, request, plan))); err != nil {
		return err
	}
	_, err = os.Stdout.Write(plan.Compose())
	return err
}

func runInit(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	environmentName := flags.String("environment", "", "Production or Staging Environment")
	configPath := flags.String("config", "", "Explicit standalone Declared Configuration path")
	selection := deploymentFlags(flags)
	nonInteractive := flags.Bool("non-interactive", false, "Read all answers from a file")
	answersPath := flags.String("answers", "", "Initialization answers path")
	companionsOnly := flags.Bool("companions", false, "Add missing companion credentials to existing encrypted secrets")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *environmentName == "" {
		return fmt.Errorf("environment is required\n%s", usage)
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("locate working directory: %w", err)
	}
	deployment, err := selection.resolve(ctx, workingDirectory, *environmentName, *configPath)
	if err != nil {
		return err
	}
	var request engine.InitRequest
	if *companionsOnly && *nonInteractive {
		request, err = engine.NewCompanionInitRequest(workingDirectory, *environmentName, *configPath, *answersPath, deployment)
	} else if *companionsOnly {
		request, err = engine.NewInteractiveCompanionInitRequest(ctx, workingDirectory, *environmentName, *configPath, os.Stdin, os.Stdout, deployment)
	} else if *nonInteractive {
		request, err = engine.NewInitRequest(workingDirectory, *environmentName, *configPath, *answersPath, deployment)
	} else {
		request, err = engine.NewInteractiveInitRequest(workingDirectory, *environmentName, *configPath, os.Stdin, os.Stdout, deployment)
	}
	if err != nil {
		return err
	}
	request = request.WithDeployment(deployment)
	report, err := engine.New().Init(ctx, request)
	if err != nil {
		return err
	}
	if report.Preserved {
		fmt.Fprintf(os.Stdout, "Preserved existing %s Environment choices and encrypted secrets.\n", report.Environment)
	} else if *companionsOnly {
		fmt.Fprintf(os.Stdout, "Saved missing %s Environment companion credentials with SOPS. Run apply with the same deployment selection to configure the services.\n", report.Environment)
	} else {
		fmt.Fprintf(os.Stdout, "Initialized %s Environment Declared Configuration and encrypted secrets.\n", report.Environment)
	}
	return nil
}
