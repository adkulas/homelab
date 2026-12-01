package acceptance_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
)

type flareSolverrFixture struct {
	helper     string
	tags       []map[string]any
	proxies    []map[string]any
	writes     int
	failCreate bool
}

func (fixture *flareSolverrFixture) serve(t *testing.T, writer http.ResponseWriter, request *http.Request) bool {
	const managedProxyPath = "/api/v1/indexerproxy/97"
	switch request.Method + " " + request.URL.Path {
	case "GET /api/v1/tag":
		_ = json.NewEncoder(writer).Encode(fixture.tags)
	case "GET /api/v1/indexerproxy":
		_ = json.NewEncoder(writer).Encode(fixture.proxies)
	case "POST /api/v1/tag":
		fixture.writes++
		var tag map[string]any
		if err := json.NewDecoder(request.Body).Decode(&tag); err != nil || tag["label"] != "flaresolverr" || len(fixture.tags) != 0 {
			t.Errorf("unexpected Prowlarr tag creation: %v, %v", tag, err)
			writer.WriteHeader(http.StatusBadRequest)
			return true
		}
		tag["id"] = float64(42)
		fixture.tags = append(fixture.tags, tag)
		writer.WriteHeader(http.StatusCreated)
	case "POST /api/v1/indexerproxy", "PUT " + managedProxyPath:
		fixture.writes++
		if _, err := os.Stat(fixture.helper); err != nil {
			t.Error("Prowlarr proxy was configured before the helper was ready")
			writer.WriteHeader(http.StatusBadGateway)
			return true
		}
		var proxy map[string]any
		if err := json.NewDecoder(request.Body).Decode(&proxy); err != nil {
			t.Errorf("decode Prowlarr proxy: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return true
		}
		proxy["id"] = float64(97)
		if request.Method == http.MethodPut {
			fixture.proxies[1] = proxy
		} else {
			fixture.proxies = append(fixture.proxies, proxy)
		}
		if err := os.WriteFile(fixture.helper+".proxy", nil, 0o600); err != nil {
			t.Errorf("write Prowlarr fixture state: %v", err)
		}
		if fixture.failCreate {
			fixture.failCreate = false
			writer.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		writer.WriteHeader(http.StatusCreated)
	case "DELETE " + managedProxyPath:
		fixture.writes++
		fixture.proxies = fixture.proxies[:1]
		if err := os.Remove(fixture.helper + ".proxy"); err != nil {
			t.Errorf("remove Prowlarr fixture state: %v", err)
		}
		writer.WriteHeader(http.StatusOK)
	default:
		return false
	}
	return true
}

func (fixture *flareSolverrFixture) exercise(t *testing.T, command *exec.Cmd, configPath, dockerLog string, indexers, applications *[]map[string]any) {
	t.Helper()
	run := func(action string, failure string) string {
		t.Helper()
		cmd := exec.Command("go", "run", "./cmd/media-stack", action, "--environment", "staging", "--config", configPath)
		cmd.Dir, cmd.Env = command.Dir, command.Env
		output, err := cmd.CombinedOutput()
		if failure == "" && err != nil || failure != "" && (err == nil || !strings.Contains(string(output), failure)) {
			t.Fatalf("%s, expected error containing %q: %v\n%s", action, failure, err, output)
		}
		return string(output)
	}
	assertPlan := func(want ...string) string {
		t.Helper()
		writes := fixture.writes
		logStart := len(readFile(t, dockerLog))
		output := run("plan", "")
		for _, line := range want {
			if !strings.Contains(output, line) {
				t.Fatalf("plan omitted %q:\n%s", line, output)
			}
		}
		if fixture.writes != writes {
			t.Fatal("plan wrote to Prowlarr")
		}
		for _, line := range strings.Split(string(readFile(t, dockerLog)[logStart:]), "\n") {
			if strings.HasPrefix(line, "stop ") || strings.HasPrefix(line, "rm ") || strings.HasPrefix(line, "compose -f - up ") ||
				strings.Contains(line, " write-flaresolverr-ownership ") || strings.HasPrefix(line, "compose -f - exec -T prowlarr rm ") {
				t.Fatalf("plan mutated Docker with %q", line)
			}
		}
		return output
	}
	assertHelper := func(exists bool) {
		t.Helper()
		_, err := os.Stat(fixture.helper)
		if exists && err != nil || !exists && !os.IsNotExist(err) {
			t.Fatalf("expected helper exists = %v, stat result %v", exists, err)
		}
	}
	assertProxy := func() {
		t.Helper()
		if len(fixture.tags) != 1 || len(fixture.proxies) != 2 {
			t.Fatalf("wanted a single shared tag and one managed proxy alongside the operator proxy: %v, %v", fixture.tags, fixture.proxies)
		}
		proxy := fixture.proxies[1]
		fields, _ := json.Marshal(proxy["fields"])
		tags, _ := json.Marshal(proxy["tags"])
		if name, _ := proxy["name"].(string); !strings.HasPrefix(name, "FlareSolverr (Media Stack) [") || proxy["implementation"] != "FlareSolverr" || proxy["configContract"] != "FlareSolverrSettings" ||
			string(tags) != "[42]" || !strings.Contains(string(fields), `"name":"host","value":"http://flaresolverr:8191"`) {
			t.Fatalf("invalid managed proxy: %v", proxy)
		}
	}
	setEnabled := func(enabled string) {
		t.Helper()
		declared := string(readFile(t, configPath))
		declared = strings.Replace(declared, "            flaresolverrEnabled: true\n", "", 1)
		declared = strings.Replace(declared, "            flaresolverrEnabled: false\n", "", 1)
		declared = strings.Replace(declared, "        staging:\n", "        staging:\n            flaresolverrEnabled: "+enabled+"\n", 1)
		writeFile(t, configPath, []byte(declared), 0o600)
	}
	if fixture.writes != 0 {
		t.Fatal("omitting the setting wrote FlareSolverr configuration")
	}
	assertHelper(false)
	operatorProxy := map[string]any{"id": float64(7), "name": "Operator proxy", "implementation": "FlareSolverr", "configContract": "FlareSolverrSettings", "tags": []int{18}}
	fixture.proxies = append(fixture.proxies, operatorProxy)
	setEnabled("true")
	writeFile(t, fixture.helper+".unowned", nil, 0o600)
	if output := assertPlan("# guide flaresolverr:"); strings.Contains(output, "# create Prowlarr FlareSolverr proxy:") {
		t.Fatal("plan offered to create a proxy despite the operator-owned helper")
	}
	run("apply", "operator-owned service")
	if err := os.Remove(fixture.helper + ".unowned"); err != nil {
		t.Fatal(err)
	}
	assertPlan("# create flaresolverr:", "# create Prowlarr FlareSolverr proxy:")
	assertHelper(false)
	fixture.failCreate = true
	run("apply", "HTTP 503")
	assertHelper(true)
	assertProxy()
	writesAfterLostResponse := fixture.writes
	run("apply", "")
	assertProxy()
	if fixture.writes != writesAfterLostResponse {
		t.Fatal("retry duplicated an API write after the create response was lost")
	}
	(*indexers)[0]["tags"] = []int{42, 18}
	*indexers = append(*indexers,
		map[string]any{"id": 99, "name": "Operator source", "definitionName": "operator-source", "tags": []int{42}},
		map[string]any{"id": 100, "name": "Other operator source", "definitionName": "other-source", "tags": []int{42, 18}},
	)
	policyBefore, _ := json.Marshal([]any{*indexers, *applications})
	fixture.proxies[1]["tags"] = []int{42, 18}
	assertPlan("# update Prowlarr FlareSolverr proxy:")
	run("apply", "")
	assertProxy()
	writes := fixture.writes
	run("apply", "")
	if fixture.writes != writes {
		t.Fatal("a converged apply wrote to the Prowlarr proxy or tag")
	}
	setEnabled("false")
	fixture.proxies[1]["fields"] = []map[string]any{{"name": "host", "value": "http://drifted:8191"}}
	assertPlan("# remove Prowlarr FlareSolverr proxy:", "# remove flaresolverr:")
	assertHelper(true)
	writeFile(t, fixture.helper+".unowned", nil, 0o600)
	writeFile(t, fixture.helper+".fail-remove", nil, 0o600)
	run("apply", "remove FlareSolverr helper")
	assertHelper(true)
	if len(fixture.proxies) != 1 || len(fixture.tags) != 1 {
		t.Fatal("disable must remove the managed proxy before stopping the helper and keep the tag and operator proxy")
	}
	assertPlan("# remove flaresolverr:")
	run("apply", "")
	assertHelper(false)
	if _, err := os.Stat(fixture.helper + ".unowned"); err != nil {
		t.Fatal("disable removed an unowned helper")
	}
	if err := os.Remove(fixture.helper + ".unowned"); err != nil {
		t.Fatal(err)
	}
	writes = fixture.writes
	run("apply", "")
	if fixture.writes != writes {
		t.Fatal("a converged disable wrote to the Prowlarr proxy or tag")
	}
	setEnabled("true")
	operatorProxy["tags"] = []int{42}
	if output := assertPlan("# guide Prowlarr FlareSolverr proxy:", "Operator proxy"); strings.Contains(output, "# create flaresolverr:") {
		t.Fatal("plan offered to create the helper despite the operator-owned proxy")
	}
	run("apply", "Operator proxy")
	assertHelper(false)
	if fixture.writes != writes || len(fixture.proxies) != 1 {
		t.Fatal("apply changed an operator-owned proxy during a conflict")
	}
	operatorProxy["tags"] = []int{18}
	operatorProxy["name"] = "FlareSolverr (Media Stack)"
	operatorProxy["fields"] = []map[string]any{{"name": "host", "value": "http://flaresolverr:8191"}}
	assertPlan("# guide Prowlarr FlareSolverr proxy:", "operator-owned proxy")
	run("apply", "operator-owned proxy")
	assertHelper(false)
	setEnabled("false")
	run("apply", "")
	if fixture.writes != writes || len(fixture.proxies) != 1 {
		t.Fatal("apply changed an operator-owned proxy with the reserved name")
	}
	operatorProxy["name"] = "Operator proxy"
	setEnabled("true")
	run("apply", "")
	assertHelper(true)
	assertProxy()
	policyAfter, _ := json.Marshal([]any{*indexers, *applications})
	if string(policyBefore) != string(policyAfter) {
		t.Fatalf("FlareSolverr transitions changed saved indexer tags, Public Torrent Sources, or Arr sync:\n%s\n%s", policyBefore, policyAfter)
	}
}
