package prowlarr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/adkulas/homelab/internal/config"
)

const (
	flareSolverrProxyPath = "/api/v1/indexerproxy"
	tagsPath              = "/api/v1/tag"
	flareSolverrProxyName = "FlareSolverr (Media Stack)"
	flareSolverrEndpoint  = "http://" + config.FlareSolverrService + ":" + config.FlareSolverrPort
	flareSolverrTag       = "flaresolverr"
	flareSolverrTimeout   = 60
)

var ErrFlareSolverrConflict = errors.New("Prowlarr FlareSolverr proxy conflict")

type ProxyAction string

const (
	ProxyCreate ProxyAction = "create"
	ProxyUpdate ProxyAction = "update"
	ProxyRemove ProxyAction = "remove"
)

type indexerProxy struct {
	ID             int     `json:"id,omitempty"`
	Name           string  `json:"name"`
	Implementation string  `json:"implementation"`
	ConfigContract string  `json:"configContract"`
	Fields         []field `json:"fields"`
	Tags           []int   `json:"tags"`
}

type tagResource struct {
	ID    int    `json:"id,omitempty"`
	Label string `json:"label"`
}

// FlareSolverrOwnership is stored alongside Prowlarr's database. The token is
// part of the proxy name so a retry can discover a create whose response was lost.
type FlareSolverrOwnership struct {
	Token   string `json:"token"`
	ProxyID int    `json:"proxyId,omitempty"`
}

func (ownership FlareSolverrOwnership) name() string {
	return flareSolverrProxyName + " [" + ownership.Token + "]"
}

// PlanFlareSolverr reports the proxy action without writing to Prowlarr.
func (client *Client) PlanFlareSolverr(ctx context.Context, enabled bool, ownership FlareSolverrOwnership) (ProxyAction, error) {
	action, _, err := client.flareSolverrChange(ctx, enabled, ownership)
	return action, err
}

// ReconcileFlareSolverr owns only the shared proxy. The tag is retained because
// its numeric identity can be referenced by indexers and other Prowlarr resources.
func (client *Client) ReconcileFlareSolverr(ctx context.Context, enabled bool, ownership FlareSolverrOwnership) (int, error) {
	action, proxy, err := client.flareSolverrChange(ctx, enabled, ownership)
	if err != nil {
		return 0, err
	}
	if enabled && len(proxy.Tags) == 0 {
		if err := client.sendJSON(ctx, http.MethodPost, tagsPath, tagResource{Label: flareSolverrTag}); err != nil {
			return 0, err
		}
		action, proxy, err = client.flareSolverrChange(ctx, true, ownership)
		if err != nil {
			return 0, err
		}
		if len(proxy.Tags) == 0 {
			return 0, fmt.Errorf("Prowlarr did not report the %q tag after creation", flareSolverrTag)
		}
	}
	switch action {
	case ProxyCreate:
		if ownership.Token == "" || ownership.ProxyID != 0 {
			return 0, fmt.Errorf("creating a FlareSolverr proxy requires a new ownership record")
		}
		if err := client.sendJSON(ctx, http.MethodPost, flareSolverrProxyPath, proxy); err != nil {
			return 0, err
		}
		_, proxy, err := client.flareSolverrChange(ctx, true, ownership)
		if err == nil && proxy.ID <= 0 {
			err = fmt.Errorf("Prowlarr did not report the managed FlareSolverr proxy after creation")
		}
		return proxy.ID, err
	case ProxyUpdate:
		return proxy.ID, client.sendJSON(ctx, http.MethodPut, fmt.Sprintf("%s/%d", flareSolverrProxyPath, proxy.ID), proxy)
	case ProxyRemove:
		return 0, client.sendJSON(ctx, http.MethodDelete, fmt.Sprintf("%s/%d", flareSolverrProxyPath, proxy.ID), nil)
	default:
		return proxy.ID, nil
	}
}

func (client *Client) flareSolverrChange(ctx context.Context, enabled bool, ownership FlareSolverrOwnership) (ProxyAction, indexerProxy, error) {
	if !enabled && ownership.Token == "" {
		return "", indexerProxy{}, nil
	}
	desired := indexerProxy{
		Name: ownership.name(), Implementation: "FlareSolverr", ConfigContract: "FlareSolverrSettings",
		Fields: []field{{Name: "host", Value: flareSolverrEndpoint}, {Name: "requestTimeout", Value: flareSolverrTimeout}},
	}
	if enabled {
		tagID, err := client.flareSolverrTagID(ctx)
		if err != nil {
			return "", indexerProxy{}, err
		}
		if tagID != 0 {
			desired.Tags = []int{tagID}
		}
	}
	var proxies []indexerProxy
	if err := client.getJSON(ctx, flareSolverrProxyPath, &proxies); err != nil {
		return "", indexerProxy{}, err
	}
	var managed indexerProxy
	for _, current := range proxies {
		nameMatches := ownership.Token != "" && current.Name == desired.Name
		idMatches := ownership.ProxyID != 0 && current.ID == ownership.ProxyID
		kindMatches := current.Implementation == desired.Implementation && current.ConfigContract == desired.ConfigContract
		if idMatches && (!nameMatches || !kindMatches) {
			return "", indexerProxy{}, fmt.Errorf("%w: the recorded proxy ID %d has an unexpected identity", ErrFlareSolverrConflict, current.ID)
		}
		if nameMatches && kindMatches && (ownership.ProxyID == 0 || idMatches) {
			if managed.ID != 0 || current.ID <= 0 {
				return "", indexerProxy{}, fmt.Errorf("%w: managed identity %q is ambiguous", ErrFlareSolverrConflict, desired.Name)
			}
			managed = current
			continue
		}
		if enabled && (reservedFlareSolverrName(current.Name) || len(desired.Tags) == 1 && slices.Contains(current.Tags, desired.Tags[0])) {
			return "", indexerProxy{}, fmt.Errorf("%w: operator-owned proxy %q already uses the reserved name or %q tag", ErrFlareSolverrConflict, current.Name, flareSolverrTag)
		}
	}
	if !enabled {
		if managed.ID == 0 {
			return "", indexerProxy{}, nil
		}
		return ProxyRemove, managed, nil
	}
	if managed.ID == 0 {
		return ProxyCreate, desired, nil
	}
	desired.ID = managed.ID
	if !slices.Equal(managed.Tags, desired.Tags) || !fieldsMatch(managed.Fields, desired.Fields) {
		return ProxyUpdate, desired, nil
	}
	return "", desired, nil
}

func reservedFlareSolverrName(name string) bool {
	name = strings.ToLower(name)
	reserved := strings.ToLower(flareSolverrProxyName)
	return name == reserved || strings.HasPrefix(name, reserved+" [")
}

func (client *Client) flareSolverrTagID(ctx context.Context) (int, error) {
	var tags []tagResource
	if err := client.getJSON(ctx, tagsPath, &tags); err != nil {
		return 0, err
	}
	var id int
	for _, tag := range tags {
		if !strings.EqualFold(tag.Label, flareSolverrTag) {
			continue
		}
		if id != 0 || tag.ID <= 0 {
			return 0, fmt.Errorf("%w: tag %q is ambiguous", ErrFlareSolverrConflict, flareSolverrTag)
		}
		id = tag.ID
	}
	return id, nil
}
