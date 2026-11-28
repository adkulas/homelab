# Media Stack Rehearsal

## Problem statement

The Media Stack has focused Go tests, opt-in tests against individual pinned services, and a CLI for verifying a running Staging Environment. A change that crosses several services still needs someone to assemble a disposable project, choose ports and storage, prepare credentials and fixtures, wait for APIs, and clean up. That setup consumes time on each change and makes it difficult to tell a product failure from a problem with the rehearsal itself.

Issue #153 exposed the gap. A VPN probe with different settings received `AUTH_FAILED`, while the same Site-owned credentials worked with the declared Canada P2P/UDP settings. Prowlarr's config file exposed its API key before the HTTP API was ready. A synthetic Shelfarr account name violated the pinned release's username rules, and an Open Library title with a subtitle caused a supposedly unambiguous release to score below the automatic selection threshold. Gluetun's deliberate restart also required the fixture webseed to follow the active network namespace. The final live proof passed after those setup details were corrected.

## Solution

Add a repository skill named `media-stack-rehearsal` and an executable runner it can invoke. Given an explicit Site and Stack Instance, the runner prepares a fresh disposable Staging project from the selected Staging configuration and the current checkout's immutable image pins. It runs the relevant preflight, starts the minimum real services needed by the chosen scenario, runs the existing CLI verification, saves sanitized evidence, and removes its resources.

Ship **audiobook acquisition as the first complete scenario**. It is the proven example that exercises source readiness, ordinary household requests, fail-closed VPN behavior, a real download, import, and playback. A second scenario should have a clear extension point, but this spec does not require implementing one.

## User stories

1. As an implementer, I can run a single command on my current checkout to prove a change across real pinned services.
2. As an operator, I can identify the source Site, Stack Instance, checkout, pins, and Docker context before a run starts.
3. As an operator, I can use the selected Site's existing VPN service credentials without copying them into a command, a log, or an application's credential document.
4. As an operator, I can run a rehearsal alongside household services without changing their containers, data, accounts, network configuration, or credentials.
5. As an implementer, I can identify a missing tool, unavailable daemon, invalid target, unhealthy VPN, or broken fixture before spending time on unrelated service startup.
6. As an implementer, I can tell whether a request, search, download, import, or playback failed, and see the relevant evidence for that phase.
7. As an implementer, I can prove missing, ambiguous, and unambiguous request behavior with controlled inputs even when Internet Archive is unavailable.
8. As an operator, I can interrupt a run or rerun it after a partial failure without inheriting its application state or deleting somebody else's resources.
9. As a reviewer, I can tell which checks actually ran, what passed, what was skipped or blocked, and which checkout and image pins produced the result.
10. As a maintainer, I can add another scenario by supplying its services, fixture and verifier, while reusing the shared setup, cleanup and reporting.

## Implementation decisions

### Skill and command surface

- Keep the skill short. It explains when to use the runner, the two entry points, the first scenario, prerequisites, what the live run changes, and how to interpret and share results. Put orchestration and validation in executable code. Use repository skill authoring guidance.
- Support a preflight mode and an explicit live mode. Both take a Site, Stack Instance, and scenario. The project is always a freshly generated Staging project. The inputs select configuration and credentials, never an existing project on which to run the verifier. Reject Production and ambiguous selection before making changes. Preflight alone may inspect local state and validate inputs. Any live image or tunnel probe must be clearly part of the opted-in live mode.
- Report the required tools and actionable installation guidance when they are missing. Check only the tools the runner and selected scenario actually use. The likely set is Git, Go or the built Media Stack CLI, Docker Engine and Compose, SOPS with a working age identity, Python 3 for the audiobook fixture, and curl if used by verification. Use the repository's supported versions and CI pins where applicable. Do not add a host ffmpeg dependency for the synthetic audio.
- Support the repository's local Linux Docker workflow and Docker Desktop with WSL 2 without requiring changes to existing Docker settings. Detect the current Docker context and daemon locality before starting. Support local contexts for these workflows and reject unsupported remote contexts before mutation. Document the Host prerequisites and any platform limitations demonstrated during implementation.

### Isolation, configuration, and secrets

- Derive the disposable configuration from the selected Staging Environment and render it through the existing Media Stack plan seam. Use the exact checkout's immutable pins. Start only the services needed by the scenario. A full household `apply` is unnecessary for the audiobook proof and must not make that proof depend on unrelated applications or a live source.
- Generate a unique run identity, Compose project name, app config volumes, network, bind and backup roots, fixture directory, and runtime secret directory. Allocate distinct loopback ports and fail safely if a port is taken before Docker binds it. Check existing resource ownership before use. Make it possible to run two rehearsals without either adopting the other's resources. Keep all generated data under the run's owned directories.
- Confine operations to resources that this run created and can identify through its recorded ownership. Never adopt an existing project because it looks like Staging. Recheck the target before a tunnel interruption or teardown. Existing Stack Instances, Staging and Production state, DNS, Traefik, boot recovery registration, backups, and Docker resources outside the run must stay untouched. Do not use daemon-wide pruning.
- Follow existing Site and Environment ownership validation when selecting credentials. Resolve the Site-owned NordVPN service credentials from the subscription document referenced by the selected Stack Instance. Create fresh disposable application credentials, even if the selected Environment already has application credentials. Keep the credentials within their separate scopes. Verify that the selected fixture app accounts meet the pinned services' input rules. Do not rewrite the checked-in SOPS documents or require the operator to provide credentials in chat.
- Materialize secrets only through the existing secret handling seam or equivalently protected, run-owned inputs. Use private directories and files. Keep plaintext out of command arguments, shell tracing, stdout, Compose output, reports, retained diagnostics, and source control. Redact service outputs before retaining them and delete transient secrets on every exit path. A stable report may contain check codes, digests, and diagnostic summaries. Do not retain actual credentials, tokens, cookies, authorization headers, or public IP addresses in shareable evidence.

### Run order and failure handling

| Phase | Required behavior |
| --- | --- |
| Validate | Resolve the exact Site and Stack Instance, tools, local Docker context, image pins, decryptability, writable paths, and required Host capabilities. Validate the disposable plan and scenario inputs. Report blockers before starting unrelated services. |
| Prove VPN | Start disposable Gluetun first, using the selected Environment's actual declared country, protocol, categories, and applicable VPN settings. Verify TUN and tunnel health before starting qBittorrent. Distinguish a missing prerequisite, observed authentication rejection, and a tunnel that fails to become healthy. Report only what the evidence supports. Do not declare credentials stale based on rejection alone, switch settings to get a pass, or retry indefinitely. |
| Start dependencies | Start the remaining pinned services. Use bounded API and authenticated readiness checks where supported. An existing container, open port, or readable key file alone does not prove readiness. |
| Validate fixtures | Confirm the pinned services accept the synthetic account and can reach the fixture source and seed from their own network vantage points. Establish evidence that the scenarios return the intended candidates. Where the app exposes the evidence only after a request, make a fixture mismatch a distinct early failure before waiting for download or import. |
| Verify | Run the existing Media Stack CLI Staging verifier with the chosen fixture. Preserve the normal public request and playback seams. Carry a finite deadline through waits and report an actionable failure with the failing phase. |
| Clean up | On success, failure, cancellation, or partial startup, stop run-owned helpers and remove only the run's containers, volumes, networks, working data, and secrets. Report cleanup failures and remaining run-owned handles separately from the original failure. Support idempotent cleanup retry using recorded ownership. Document how to recover after an uncatchable interruption. |

### Audiobook scenario

- Reuse the repository's generated audiobook source, Cardigann definition, torrents, synthetic audio, receipt log, and legal audiobook verification manifest. Use Gluetun, qBittorrent, Prowlarr, Shelfarr, and Audiobookshelf at the checkout's pins. Start the controlled Prowlarr source with an empty live source catalog and explicitly approve only the fixture definition for the disposable Shelfarr instance. Direct book providers stay disabled throughout the proof.
- Register the source through Prowlarr's supported interface and run a real readiness check before issuing requests. Use one ordinary Shelfarr account for all three requests. Keep the operator observation path separate from the ordinary requester. Use the current fixture's valid account and exact work titles rather than assuming that display titles and upstream metadata are identical.
- A missing result must produce a fresh receipt from the controlled source with zero results and an observable scheduled retry. A source timeout or failed integration must not satisfy that case. An ambiguous result must produce two eligible high-confidence candidates and wait for review without sending a torrent to qBittorrent. A single eligible release must be searched for promptly, selected automatically, and matched by exact info hash in the `books` category.
- Automate the fixture webseed's lifecycle through the intentional Gluetun stop and recovery. If using a loopback seed, attach it to the disposable Gluetun namespace and ensure it is reachable again after recovery without a manual timing step. Keep qBittorrent in Gluetun for acquisition, and never relax the firewall or route torrent traffic outside that boundary to make a test pass.
- Verify the source file survives import and the completed job remains available to seed. Observe shared inode identity where supported and follow the existing verifier's rules for filesystems that cannot hardlink. Require Audiobookshelf to scan the matching imported title and serve actual audio. The optional Internet Archive lookup has its own outcome. An external outage is a warning when the controlled chain passes and never excuses a failed controlled check.

### Results and handoff

- Provide a concise human result and a versioned machine-readable report. Include run identity, Site and Stack Instance, scenario, revision and dirty-tree status, configuration identity and pin digest, relevant tool versions and Docker platform, phase results with elapsed time, verifier diagnostic codes, cleanup outcome, and paths to sanitized evidence. A dirty-tree run is useful during development and must be identified as such.
- Distinguish success with warnings, a missing prerequisite, a controlled integration failure, cancellation, and failed or incomplete cleanup. A required phase that was skipped or did not finish cannot produce a successful proof. Preserve the primary failure when cleanup also fails. Keep the result and useful sanitized excerpts after the disposable project is removed.
- The proof is development and review evidence. It is not a Promotion artifact or authorization to change a household Environment. Keep normal test runs offline with respect to live Staging. The live scenario is opt-in and is not a new default CI requirement.

## Testing decisions

Use the runner's public command and result as the main acceptance seam. Exercise a minimal set of controlled subprocess fixtures or service boundaries to induce failures. Assert the resulting resources, diagnostic codes, exit status and cleanup, rather than duplicating the runner's command sequence in a test. Use the existing CLI verification report and real pinned app APIs for the opt-in live proof. Reuse patterns from the pinned service and disposable Restore Drill tests, the audiobook CLI fixture tests, and the repository test runner.

| ID | Acceptance criterion | Evidence |
| --- | --- | --- |
| R1 | The skill gives an implementer a single documented command for preflight and one for a live audiobook rehearsal. Both require an explicit selection. | Run the documented commands from a fresh checkout. Confirm invalid input, Production, and unsupported contexts fail before mutation. |
| R2 | A run uses the selected Staging configuration and checkout pins, with a fresh project and disposable application credentials. | Observe the rendered plan, selected pin digest, fresh identities, loopback ports, and run-owned paths. Include a collision or simultaneous-run case. |
| R3 | Missing tools, an inaccessible daemon or age identity, failed scope validation, and an unavailable TUN device surface actionable blockers. | Induce representative failures at the command seam. Verify no unrelated app starts and no successful proof is reported. |
| R4 | The VPN probe uses the exact declared settings and qBittorrent waits for Gluetun. | Use an unhealthy or rejected fixture and observe bounded termination before qBittorrent startup. The live proof also records egress separation, fail-closed interruption, and recovery. |
| R5 | API readiness and fixture reachability are checked before downstream proof. | Exercise delayed readiness and a fixture that cannot be reached. Verify the pinned fixture's accepted account, source responses, and automatic seed recovery in the live run. |
| R6 | Real ordinary requests show scheduled retry, ambiguity held for review, and one automatic acquisition. | One completed live run records fresh zero/two/one search receipts, two eligible ambiguous candidates, no ambiguous dispatch, and the exact successful torrent hash. |
| R7 | The completed torrent lands in the shared `books` category, remains available to seed, and reaches playable Audiobookshelf audio. | The live CLI reports the completed job, source retention, inode observation, and authenticated playback after scan. |
| R8 | Public source failure and controlled chain failure are distinct. | A controlled fixture passes despite a simulated Internet Archive outage. A broken controlled source, acquisition, import, or playback cannot return success. Prefer focused cases that demonstrate this boundary. |
| R9 | Success, failure, partial startup, and cancellation use targeted cleanup, and the report survives. | Assert no run-owned resources or plaintext remain after normal exit paths, unrelated resources survive, and a simulated cleanup failure produces usable ownership and retry information. |
| R10 | Secrets do not appear in shareable evidence. | Use sentinel credentials and tokens in fixture calls and injected service output. Check captured output, reports, retained diagnostics, and headers or command arguments where applicable. |
| R11 | The runner is repeatable and the result identifies the code and pins actually exercised. | Run twice with fresh state. Verify that the second run does not use previous requests or files, and compare run identity, checkout, pin digest, result, and cleanup evidence. At least one complete real rehearsal is required before claiming live verification. |
| R12 | Normal repository tests stay independent of Docker, the household Site, and third-party APIs for this feature. | Run focused tests with live opt-ins off, then the full repository suite. Report any unrelated failures with baseline evidence instead of hiding them. |

## Out of scope

- Additional movie, series, ebook, or Restore Drill scenarios in this slice. The runner should make them possible later.
- Replacing `media-stack test`, integrating baseline comparison into it, or changing the generic `implement` skill.
- Changing Media Stack acquisition policy, service pins, Site Inventory schema, existing deployment behavior, or the approval rules for Promotion.
- Deploying, upgrading, interrupting, or cleaning up household Staging or Production projects. Rotating credentials, altering VPN subscription settings, or installing host-level dependencies without appropriate authorization.
- Publishing a new issue, opening a PR, merging, or treating a rehearsal report as authorization for any of those actions.

## Further notes

- [Issue #153 and its acceptance criteria](https://github.com/adkulas/homelab/issues/153) and [merged PR #162](https://github.com/adkulas/homelab/pull/162) are the starting point. The implementation session should start from current `main` with #162 included and carry this spec into the implementation branch.
- Read the [audiobook verification runbook](../../services/media/README.md#rehearse-audiobook-acquisition), [Media Stack test skill](../../.agents/skills/media-stack-test/SKILL.md), and [upgrade skill](../../.agents/skills/media-stack-upgrade/SKILL.md). Use the new skill for a fresh disposable proof. The upgrade skill still owns rehearsal of a merged pin change on authorized Staging and subsequent Promotion preparation.
- Respect [ADR 0003 on Environment isolation](../adr/0003-isolate-production-and-staging.md), [ADR 0004 on Site Inventory and placement](../adr/0004-site-inventory-and-host-assigned-stack-instances.md), and [ADR 0011 on credential ownership](../adr/0011-scope-media-credentials-to-stack-instances.md).
- The first implementation slice should run an isolated, bounded VPN probe with the selected declared settings and demonstrate cleanup. Add the generated audiobook source and real request-to-playback proof next. Finish with the short skill, operator documentation, and the full acceptance review.
