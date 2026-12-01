package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"

	"github.com/adkulas/homelab/internal/config"
	"github.com/adkulas/homelab/internal/prowlarr"
	"github.com/adkulas/homelab/internal/topology"
)

const flareSolverrOwnershipPath = "/config/.media-stack-flaresolverr.json"
const flareSolverrTokenBytes = 12

func reconcileFlareSolverr(ctx context.Context, plan Plan, environment config.Environment, client *prowlarr.Client) error {
	containers, err := observeDockerResources(ctx, "ps", "--all", "--no-trunc",
		"--filter", "label=com.docker.compose.project="+environment.ProjectName,
		"--filter", "label=com.docker.compose.service="+config.FlareSolverrService,
		"--format", "{{json .}}")
	if err != nil {
		return fmt.Errorf("observe FlareSolverr helper: %w", err)
	}
	var owned []dockerResource
	for _, container := range containers {
		if !isFlareSolverrContainer(container, environment.ProjectName) {
			continue
		}
		if hasFlareSolverrOwnerLabel(container) {
			if container.ID == "" {
				return fmt.Errorf("Docker did not report an ID for the owned FlareSolverr helper")
			}
			owned = append(owned, container)
		} else if environment.FlareSolverrEnabled {
			return fmt.Errorf("FlareSolverr helper conflict: the Environment contains an operator-owned service named %s", config.FlareSolverrService)
		}
	}
	ownership, err := readFlareSolverrOwnership(ctx, plan)
	if err != nil {
		return err
	}
	if environment.FlareSolverrEnabled {
		action, err := client.PlanFlareSolverr(ctx, true, ownership)
		if err != nil {
			return err
		}
		if output, err := runDockerCompose(ctx, plan, "up", "-d", "--wait", "--wait-timeout", topology.FlareSolverrStartupSeconds, config.FlareSolverrService); err != nil {
			return fmt.Errorf("start FlareSolverr helper: %w: %s", err, output)
		}
		if ownership.Token == "" || action == prowlarr.ProxyCreate && ownership.ProxyID != 0 {
			var token [flareSolverrTokenBytes]byte
			if _, err := rand.Read(token[:]); err != nil {
				return fmt.Errorf("generate FlareSolverr proxy identity: %w", err)
			}
			ownership = prowlarr.FlareSolverrOwnership{Token: hex.EncodeToString(token[:])}
			if err := writeFlareSolverrOwnership(ctx, plan, ownership); err != nil {
				return err
			}
		}
		id, err := client.ReconcileFlareSolverr(ctx, true, ownership)
		if err != nil || id == ownership.ProxyID {
			return err
		}
		ownership.ProxyID = id
		return writeFlareSolverrOwnership(ctx, plan, ownership)
	}
	if _, err := client.ReconcileFlareSolverr(ctx, false, ownership); err != nil {
		return err
	}
	if ownership.Token != "" {
		if output, err := runDockerCompose(ctx, plan, "exec", "-T", "prowlarr", "rm", "-f", flareSolverrOwnershipPath); err != nil {
			return fmt.Errorf("clear FlareSolverr proxy ownership: %w: %s", err, output)
		}
	}
	for _, container := range owned {
		if container.State != "exited" && container.State != "created" {
			if output, err := exec.CommandContext(ctx, "docker", "stop", container.ID).CombinedOutput(); err != nil {
				return fmt.Errorf("stop FlareSolverr helper: %w: %s", err, output)
			}
		}
		if output, err := exec.CommandContext(ctx, "docker", "rm", container.ID).CombinedOutput(); err != nil {
			return fmt.Errorf("remove FlareSolverr helper: %w: %s", err, output)
		}
	}
	return nil
}

func readFlareSolverrOwnership(ctx context.Context, plan Plan) (prowlarr.FlareSolverrOwnership, error) {
	const read = `if [ -e "$1" ]; then cat "$1"; else printf 'null\n'; fi`
	output, err := runDockerCompose(ctx, plan, "exec", "-T", "prowlarr", "sh", "-c", read, "read-flaresolverr-ownership", flareSolverrOwnershipPath)
	if err != nil {
		return prowlarr.FlareSolverrOwnership{}, fmt.Errorf("read FlareSolverr proxy ownership: %w: %s", err, output)
	}
	var ownership *prowlarr.FlareSolverrOwnership
	if err := json.Unmarshal(output, &ownership); err != nil {
		return prowlarr.FlareSolverrOwnership{}, fmt.Errorf("decode FlareSolverr proxy ownership: %w", err)
	}
	if ownership == nil {
		return prowlarr.FlareSolverrOwnership{}, nil
	}
	token, err := hex.DecodeString(ownership.Token)
	if err != nil || len(token) != flareSolverrTokenBytes || ownership.ProxyID < 0 {
		return prowlarr.FlareSolverrOwnership{}, fmt.Errorf("invalid FlareSolverr proxy ownership record")
	}
	return *ownership, nil
}

func writeFlareSolverrOwnership(ctx context.Context, plan Plan, ownership prowlarr.FlareSolverrOwnership) error {
	data, err := json.Marshal(ownership)
	if err != nil {
		return err
	}
	const write = `set -e; tmp=$(mktemp "$1.XXXXXX"); trap 'rm -f "$tmp"' EXIT; printf '%s\n' "$2" > "$tmp"; mv -f "$tmp" "$1"`
	if output, err := runDockerCompose(ctx, plan, "exec", "-T", "prowlarr", "sh", "-c", write, "write-flaresolverr-ownership", flareSolverrOwnershipPath, string(data)); err != nil {
		return fmt.Errorf("write FlareSolverr proxy ownership: %w: %s", err, output)
	}
	return nil
}

func isFlareSolverrContainer(container dockerResource, project string) bool {
	return composeLabel(container.Labels, "com.docker.compose.project") == project &&
		composeLabel(container.Labels, "com.docker.compose.service") == config.FlareSolverrService &&
		!strings.EqualFold(composeLabel(container.Labels, "com.docker.compose.oneoff"), "true")
}

func hasFlareSolverrOwnerLabel(container dockerResource) bool {
	return composeLabel(container.Labels, topology.FlareSolverrOwnerLabel) == "true"
}
