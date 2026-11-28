package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type rehearsalOwner struct {
	SchemaVersion string          `json:"schemaVersion"`
	RunID         string          `json:"runId"`
	Project       string          `json:"project"`
	Daemon        rehearsalDaemon `json:"docker"`
	Started       bool            `json:"dockerMutationAuthorized"`
}

type rehearsalCleanup struct {
	Status    string   `json:"status"`
	Remaining []string `json:"remaining,omitempty"`
}

var rehearsalID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func randomRehearsalID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func rehearsalLock(directory string) (*os.File, error) {
	path := filepath.Join(directory, "active.lock")
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open rehearsal lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		return nil, fmt.Errorf("cannot lock rehearsal directory; wait for the active run to exit")
	}
	return file, nil
}

func writeRehearsalJSON(directory, name string, value any) error {
	contents, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeSecretAtomic(filepath.Join(directory, name), append(contents, '\n'))
}

type rehearsalResource struct {
	kind, id string
	owned    bool
}

func (owner rehearsalOwner) resources(ctx context.Context) ([]rehearsalResource, error) {
	var found []rehearsalResource
	projectLabel := "com.docker.compose.project=" + owner.Project
	runLabel := rehearsalLabel + "=" + owner.RunID
	for _, kind := range []string{"container", "volume", "network"} {
		ids := map[string]bool{}
		columns := "{{.ID}}"
		if kind == "volume" {
			columns = "{{.Name}}"
		}
		for _, filter := range []string{"label=" + projectLabel, "label=" + runLabel, "name=" + owner.Project} {
			args := []string{kind, "ls", "--filter", filter, "--format", columns}
			if kind == "container" {
				args = append(args, "--all", "--no-trunc")
			} else if kind == "network" {
				args = append(args, "--no-trunc")
			}
			output, err := owner.Daemon.output(ctx, args...)
			if err != nil {
				return nil, fmt.Errorf("list rehearsal %ss", kind)
			}
			for _, id := range strings.Fields(string(output)) {
				ids[id] = true
			}
		}
		for id := range ids {
			resource, err := owner.identify(ctx, kind, id)
			if err != nil {
				return nil, err
			}
			found = append(found, resource)
		}
	}
	return found, nil
}

var dockerResourceID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func (owner rehearsalOwner) identify(ctx context.Context, kind, id string) (rehearsalResource, error) {
	if !dockerResourceID.MatchString(id) {
		return rehearsalResource{}, fmt.Errorf("invalid Docker resource identity")
	}
	field := ".Labels"
	if kind == "container" {
		field = ".Config.Labels"
	}
	output, err := owner.Daemon.output(ctx, kind, "inspect", "--format", "{{json "+field+"}}", id)
	var labels map[string]string
	if err != nil || json.Unmarshal(output, &labels) != nil {
		return rehearsalResource{}, fmt.Errorf("inspect rehearsal %s labels", kind)
	}
	project := labels["com.docker.compose.project"]
	owned := labels[rehearsalLabel] == owner.RunID && (project == owner.Project || (kind == "container" && project == ""))
	return rehearsalResource{kind: kind, id: id, owned: owned}, nil
}

func (run *rehearsal) checkOwnership(ctx context.Context, allowOwned bool) error {
	facts, err := run.owner.Daemon.facts(ctx)
	if err != nil || facts.ID != run.owner.Daemon.ID {
		return blocker("DOCKER_IDENTITY_CHANGED", "Check the selected local Docker daemon identity before retrying.")
	}
	resources, err := run.owner.resources(ctx)
	if err != nil {
		return blocker("DOCKER_OWNERSHIP_UNAVAILABLE", "Ensure the local daemon can enumerate and inspect projects.")
	}
	for _, resource := range resources {
		if !allowOwned || !resource.owned {
			return blocker("PROJECT_COLLISION", "A Docker resource already matches this project without confirmed ownership. No resource was adopted.")
		}
	}
	return nil
}

func cleanupRehearsal(ctx context.Context, directory string, owner rehearsalOwner) rehearsalCleanup {
	cleanup := rehearsalCleanup{Status: "complete"}

	if owner.Started {
		facts, err := owner.Daemon.facts(ctx)
		if err != nil || facts.ID != owner.Daemon.ID {
			cleanup.Remaining = append(cleanup.Remaining, "docker project "+owner.Project+" (daemon identity unavailable)")
		} else if resources, err := owner.resources(ctx); err != nil {
			cleanup.Remaining = append(cleanup.Remaining, "docker project "+owner.Project+" (inventory unavailable)")
		} else {
			for _, resource := range resources {
				if !resource.owned {
					continue
				}
				current, err := owner.identify(ctx, resource.kind, resource.id)
				if err != nil || !current.owned {
					continue
				}
				args := []string{resource.kind, "rm"}
				if resource.kind == "container" {
					args = append(args, "--force", "--volumes")
				}
				_, _ = owner.Daemon.output(ctx, append(args, resource.id)...)
			}
			remaining, err := owner.resources(ctx)
			if err != nil {
				cleanup.Remaining = append(cleanup.Remaining, "docker project "+owner.Project+" (final inventory unavailable)")
			} else {
				for _, resource := range remaining {
					if resource.owned {
						cleanup.Remaining = append(cleanup.Remaining, resource.kind+" "+resource.id)
					}
				}
			}
		}
	}
	// Drop transient plaintext even if the daemon is unavailable.
	if err := os.RemoveAll(filepath.Join(directory, "work", "secrets")); err != nil {
		cleanup.Remaining = append(cleanup.Remaining, "work/secrets")
	}
	if err := os.RemoveAll(filepath.Join(directory, "work")); err != nil {
		cleanup.Remaining = append(cleanup.Remaining, "work")
	}
	if len(cleanup.Remaining) != 0 {
		cleanup.Status = "incomplete"
	}
	return cleanup
}

func RetryRehearsalCleanup(ctx context.Context, directory string) error {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("select the private rehearsal evidence directory")
	}
	lock, err := rehearsalLock(directory)
	if err != nil {
		return err
	}
	defer lock.Close()
	contents, err := os.ReadFile(filepath.Join(directory, "ownership.json"))
	if err != nil {
		return fmt.Errorf("read recorded rehearsal ownership: %w", err)
	}
	var owner rehearsalOwner
	if json.Unmarshal(contents, &owner) != nil || owner.SchemaVersion != rehearsalSchema || !rehearsalID.MatchString(owner.RunID) ||
		owner.Project != rehearsalPrefix+owner.RunID || filepath.Base(directory) != owner.Project || !dockerDaemonID.MatchString(owner.Daemon.ID) {
		return fmt.Errorf("rehearsal ownership record does not match this directory")
	}
	bound, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	result := cleanupRehearsal(bound, directory, owner)
	err = writeRehearsalJSON(directory, "cleanup-retry.json", result)
	if result.Status != "complete" {
		return errors.Join(err, fmt.Errorf("cleanup is incomplete; see cleanup-retry.json"))
	}
	return err
}

// Compose v2 and v5 return a JSON object per row. An empty list means nothing
// has started. Some versions also wrap the rows in an array.
func decodeGluetunStatus(output []byte, status any) error {
	data := bytes.TrimSpace(output)
	if len(data) == 0 {
		return nil
	}
	if data[0] == '[' {
		var rows []json.RawMessage
		if err := json.Unmarshal(data, &rows); err != nil {
			return err
		}
		switch len(rows) {
		case 0:
			return nil
		case 1:
			data = rows[0]
		default:
			return fmt.Errorf("multiple Gluetun instances")
		}
	}
	return json.Unmarshal(data, status)
}
