# Gaming Image Canary (Sunshine security + exact-hardware gate)

Every gaming session activation is gated on the runtime image being listed in
`gaming.approvedImages` (`deploy/system/values-k3s.yaml` → the
`flexinfer-gaming-policy` ConfigMap). The list ships **empty** and only a
digest that passed this canary may be added. There is deliberately no
in-session override: a `GamingSession` cannot approve its own image.

## Why the gate exists

- The last known-streaming pin, Sunshine `2025.924.154138`
  (`build/Dockerfile.runtime`), is affected by
  [GHSA-ph75-mgxh-mv57 / CVE-2026-32253](https://github.com/SunshineStream/Sunshine/security/advisories/GHSA-ph75-mgxh-mv57),
  a **critical remote authentication bypass** fixed in `v2026.516.143833`.
- The patched `2026.516` release was already tried here and **reverted the
  same day**: its wlroots capture path (broken from `v2026.407`, Sunshine
  [#5018](https://github.com/SunshineStream/Sunshine/issues/5018)) segfaults on
  stream start on the exact `cblevins-7900xtx` headless sway + AMD VAAPI
  stack (`f88f8678b` → `de205c44a`). Upstream merged
  [PR #5030](https://github.com/SunshineStream/Sunshine/pull/5030) for
  wlroots/multi-GPU/AMD DMA-BUF problems, but a release note is not proof on
  this host.

So: the old image is insecure, and the first patched image did not stream
here.

### State on 2026-12-30

- The published advisory list has grown since the gate was set. `2025.924` is
  affected by six of the seven advisories on the
  [project's advisory page](https://github.com/SunshineStream/Sunshine/security/advisories);
  the newest, GHSA-fp6g-27w5-489j (local privilege escalation on Linux), is
  fixed in `v2026.914.233613`. That release is the newest stable one and the
  only stable one clear of every published advisory. `v2026.906` is not a
  candidate: it still has GHSA-fp6g-27w5-489j and broke wlroots capture on some
  AMD hosts (Sunshine #5671, fixed in 914 by PR #5699).
- **Candidate: `v2026.914.233613`.** It has not streamed on this host. A first
  canary on 2026-12-07 started the candidate in an isolated container beside
  inference and saw the web UI answer 401 without credentials; it ended before
  any client connected, so it proves nothing about capture or encode.
- What the launch script does for this release (`build/sunshine-headless.sh`,
  checked against the 914 source, none of it run against a live stream yet):
  - Names the web UI's origins in `csrf_allowed_origins`. From `v2026.516` the
    web UI refuses state-changing calls (entering a pairing PIN, saving
    settings, setting the password) from any origin but localhost, and on a
    headless host the UI is always opened from another machine. The default
    list is the host's name, its `.local` name and its IPv4 addresses; set
    `GAMING_WEBUI_ORIGINS` on the profile to override it.
  - Sets `encoder = vaapi` on every start. 914 probes Vulkan encode before
    VA-API when no encoder is named.
- Still to watch in the kill test:
  - **Input.** `v2026.906` replaced the input library (libvirtualhid). On
    Linux it still creates devices through `/dev/uinput`, but device names and
    the controller identity a game sees may differ from the June test.
  - **Frame rate.** Sunshine #5751 (open) reports wlroots capture delivering
    about two thirds of the requested rate on Ubuntu 24.04 with headless sway
    and an RX 7900 (120 requested, 64 to 73 delivered), on 516 and later.
    Record the delivered rate at each client's mode.
- The crash that reverted `2026.516` here was attributed to Sunshine #5018.
  Upstream closed #5018 with PR #5030, and both shipped in `2026.516`, the
  release that crashed. The crash on this host may be a different fault, so a
  pass on 914 has to come from the stream, not from the changelog.

## Building a candidate

Build on the cluster BuildKit with the `publish_gaming_rocm_gfx1100` build
arguments (`.gitlab/ci/runtime-publish.yml`), plus the candidate version and
its package digest, under a tag of its own. The floating
`runtime:rocm-gfx1100-gaming` tag and the Dockerfile pin stay as they are until
a candidate passes.

```bash
# build/.runtime-env must exist first: copy the block the CI job writes.
cluster-buildkit build -f build/Dockerfile.runtime \
  --build-arg BASE_IMAGE="rocm/vllm-dev:rocm7.2_navi_ubuntu24.04_py3.12_pytorch_2.9_vllm_0.14.0rc0" \
  --build-arg GO_VERSION=<as in the CI job> \
  --build-arg GPU_VENDOR=amd --build-arg GPU_ARCH=gfx1100 \
  --build-arg INCLUDE_VLLM=false --build-arg INCLUDE_LLAMACPP=false \
  --build-arg INCLUDE_OLLAMA=false --build-arg INCLUDE_DIFFUSERS=false \
  --build-arg INCLUDE_BITSANDBYTES=false --build-arg INCLUDE_STEAM=false \
  --build-arg INCLUDE_QUANTIZER=false --build-arg INCLUDE_GAMING=true \
  --build-arg SUNSHINE_VERSION=<candidate-version> \
  --build-arg SUNSHINE_DEB_SHA256=<asset digest from the release page> \
  -t registry.harbor.lan/flexinfer/runtime:rocm-gfx1100-gaming-sunshine-<version>-canary-<commit> \
  --push .
```

The Dockerfile resolves both package names upstream has used (renamed at
`v2026.906`), and fails the build when `SUNSHINE_DEB_SHA256` is set and the
download does not match. Record the pushed digest. For `v2026.914.233613` the
asset digest is
`c38e9c705f650f8705f61702717e99bec34044c5028fcb8f23a08fe041292c21`.

`./build/build-runtime.sh gfx1100-gaming --push` with `SUNSHINE_VERSION` and
`SUNSHINE_DEB_SHA256` in the environment builds the same image through the
`7900xtx` Docker context when that host is up.

## The 30-minute kill test (exact hardware, isolated)

Run against an **isolated** runtime container on `cblevins-7900xtx` (not the
live DaemonSet), LAN-restricted:

1. Start the candidate image privileged with `/dev/dri`, `/dev/uinput`,
   `/dev/input`, `/run/udev`, host network, on the node.
2. Confirm the Sunshine version reports the security fix, and that capture
   binds headless sway on `renderD128` (NAVI31, **not** the iGPU) with
   h264/hevc/av1 VAAPI encoders probed.
3. Pair and connect the Steam Deck via Moonlight at 1280x800/60. Entering the
   pairing PIN in the web UI from another machine also proves the
   `csrf_allowed_origins` setting; a "Missing CSRF token" error means the
   origin the browser used is not on the list.
4. Play 15 minutes of real motion with controller input and audio; disconnect
   and reconnect once. Note the delivered frame rate from Moonlight's
   performance overlay (see Sunshine #5751 above), and repeat a short
   connection from the Mac at 3440x1440.
5. PASS requires: no Sunshine segfault (check node `dmesg`, not container
   logs — the crash logs nothing), no backend restart
   (`flexinfer_runtime_gaming_backend_restarts_total` flat), no black frames,
   no capture-device switch, no sustained decoder failures on the Deck.
6. Security check: an unpaired client must not be able to establish an
   authenticated control session against the web UI/API.

Prior art: `.loom/killtest-gaming-sunshine-gfx1100-2026-06-30.md` (original
substrate proof), `docs/user/gaming-mode-runbook.md` (diagnosis table).

## On pass

1. Add the digest to `gaming.approvedImages` in
   `deploy/system/values-k3s.yaml` with a dated comment naming the Sunshine
   version and this canary. Merge; Flux updates the policy ConfigMap.
2. Update the `SUNSHINE_VERSION` pin + window comment in
   `build/Dockerfile.runtime` to the passing version.
3. Restore the gaming stanza on the `gfx1100` runtime profile (image digest,
   `hostNetwork: true`, `gaming: true`, input/udev/gaming-data mounts,
   `GAMING_*` env) — shape in commit `0de40f610`. From then on the node is
   statically gaming-capable and sessions are purely
   `flexinfer game start/stop`.

## On fail

Keep `approvedImages` empty. Sessions stay refused with
`CapabilityReady=False/ImageNotApproved` — the lease/CLI UX must not ship on
top of a vulnerable or crashing streaming runtime. File the failure evidence
next to this doc and try the next candidate class.
