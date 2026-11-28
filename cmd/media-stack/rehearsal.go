package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/adkulas/homelab/internal/engine"
	"github.com/adkulas/homelab/internal/siteinventory"
)

var rehearsalSelection = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func runRehearsal(ctx context.Context, args []string) error {
	if len(args) == 2 && args[0] == "cleanup" {
		if err := engine.RetryRehearsalCleanup(ctx, args[1]); err != nil {
			return operationalFailure{err}
		}
		fmt.Println("Rehearsal cleanup complete")
		return nil
	}
	if len(args) == 0 || (args[0] != "preflight" && args[0] != "live") {
		return fmt.Errorf("usage: media-stack rehearsal preflight|live --site NAME --instance NAME --scenario audiobook|ebook; media-stack rehearsal cleanup RUN_DIRECTORY")
	}
	if err := rejectRepeatedRehearsalSelection(args[1:]); err != nil {
		return err
	}
	flags := flag.NewFlagSet("rehearsal "+args[0], flag.ContinueOnError)
	site := flags.String("site", "", "source Site")
	instance := flags.String("instance", "", "source Media Stack Instance")
	scenario := flags.String("scenario", "", "rehearsal scenario")
	environment := flags.String("environment", "staging", "source Environment (staging)")
	vpnOnly := flags.Bool("vpn-only", false, "run the isolated VPN probe and cleanup without starting applications")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || (*vpnOnly && args[0] != "live") {
		return fmt.Errorf("invalid rehearsal arguments")
	}
	if *site == "" || *instance == "" || *scenario == "" {
		return fmt.Errorf("rehearsal requires explicit --site, --instance and --scenario")
	}
	if *environment != "staging" {
		return fmt.Errorf("rehearsal requires Staging")
	}
	if !rehearsalSelection.MatchString(*site) || !rehearsalSelection.MatchString(*instance) || (*scenario != "audiobook" && *scenario != "ebook") {
		return fmt.Errorf("select a valid Site, Stack Instance and rehearsal scenario (audiobook or ebook)")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err := engine.RepositoryRoot(cwd)
	if err != nil {
		return err
	}

	options := engine.RehearsalOptions{
		Root: root, Site: *site, Instance: *instance, Scenario: *scenario,
		Live: args[0] == "live", VPNOnly: *vpnOnly, Output: os.Stdout,
		Resolve: func(ctx context.Context) (*engine.Deployment, error) {
			return siteinventory.ResolveMedia(ctx, root, siteinventory.SiteName(*site), siteinventory.StackInstanceName(*instance), "staging")
		},
	}
	directory, result, err := engine.RunRehearsal(ctx, options)
	if directory != "" {
		fmt.Printf("Rehearsal %s. Evidence %s\n", result, filepath.Join(directory, "report.json"))
	}
	if err != nil {
		return operationalFailure{err}
	}
	return nil
}

func rejectRepeatedRehearsalSelection(args []string) error {
	seen := map[string]bool{}
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch name {
		case "site", "instance", "environment", "scenario":
			if seen[name] {
				return fmt.Errorf("ambiguous rehearsal selection: --%s must appear once", name)
			}
			seen[name] = true
		}
	}
	return nil
}
