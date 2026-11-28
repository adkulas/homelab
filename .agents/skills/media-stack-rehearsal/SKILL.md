---
name: media-stack-rehearsal
description: Rehearse Media Stack acquisition changes through a fresh disposable Staging project at the current checkout's immutable pins.
---

# Rehearse the Media Stack

Use the runner for the audiobook request-to-playback scenario. Select the
source Site and Stack Instance explicitly. Build the checkout's CLI using the
[prerequisites and runbook](../../../services/media/README.md#rehearse-audiobook-acquisition).

```sh
./bin/media-stack rehearsal preflight --site SITE --instance INSTANCE --scenario audiobook
./bin/media-stack rehearsal live --site SITE --instance INSTANCE --scenario audiobook
```

Preflight validates the selection and local setup. Run live when authorized to
use the Site's VPN subscription and create temporary Docker resources. Live
starts Gluetun first, then the pinned apps and controlled fixture. It interrupts
and restores the disposable tunnel, checks the request through playback, and
cleans the project. Add `--vpn-only` to live to isolate the tunnel probe.

Report the run's revision, result, and cleanup status. Share the sanitized
report and verification evidence from the printed directory. For incomplete
cleanup, use the recorded directory and the runbook's cleanup command.
