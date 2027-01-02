#!/bin/bash
# Sunshine headless wrapper — GPU-accelerated game streaming for Moonlight.
#
# Replaces the Xvfb-based steam-headless.sh (software GL, never ran a game).
# Brings up a headless GPU-accelerated wlroots (sway) session and a Sunshine
# host that Moonlight clients pair against. Launched by flexinfer-runtime when
# gaming mode is activated (NodeMode=gaming). The AMD/RDNA3 substrate — Mesa
# RADV render + VA-API HW encode inside a privileged container with /dev/dri —
# was validated by Slice 1's kill-test
# (.loom/killtest-gaming-sunshine-gfx1100-2026-06-30.md).
#
# Compositor is sway (headless wlroots): gamescope is not packaged for Ubuntu
# 24.04. Sunshine captures sway's wlr-screencopy output and HW-encodes it.
#
# Process/user split (Steam refuses to run as uid 0):
#   gamer (non-root): dbus session bus, PipeWire stack, sway (+ Xwayland for
#                     Steam's X11 client), Steam.
#   root:             avahi (mDNS discovery) and Sunshine — Sunshine needs
#                     /dev/uinput for virtual gamepad/mouse input, and as root
#                     it can reach the gamer session's Wayland/Pulse sockets.
#   pod mounts:       /dev/input, /dev/uinput, and /run/udev so libinput sees
#                     Sunshine's virtual devices inside the sway session.
#
# Persistent state lives under GAMING_STATE_DIR (a hostPath volume on the
# gaming node — deploy/system/values-k3s.yaml gfx1100 profile):
#   sunshine/  — sunshine.conf, pairing state, apps.json, and Sunshine's
#                TLS credentials (survives restarts: Moonlight clients stay
#                paired)
#   home/      — gamer $HOME: Steam client, account login, game library
set -euo pipefail

# ── GPU selection (AMD/RDNA3) ─────────────────────────────────────────────────
# This host exposes multiple DRM render nodes (dGPU renderD128 + iGPU renderD129
# on cblevins-7900xtx). Pin the discrete card explicitly for BOTH render and
# encode — VA-API device auto-selection is buggy (Sunshine #2521/#4555) and the
# compositor must render on the dGPU, not llvmpipe/iGPU.
: "${GAMING_RENDER_NODE:=/dev/dri/renderD128}"   # NAVI31 (7900 XTX)
export LIBVA_DRIVER_NAME="${LIBVA_DRIVER_NAME:-radeonsi}"
export WLR_RENDER_DRM_DEVICE="${WLR_RENDER_DRM_DEVICE:-$GAMING_RENDER_NODE}"

# ── Persistent state + non-root session user ─────────────────────────────────
GAMING_STATE_DIR="${GAMING_STATE_DIR:-/var/lib/flexinfer-gaming}"
GAMING_USER="${GAMING_USER:-gamer}"
GAMING_UID="${GAMING_UID:-1000}"
GAMER_HOME="${GAMING_STATE_DIR}/home"
SUNSHINE_STATE_DIR="${GAMING_STATE_DIR}/sunshine"
SUNSHINE_HOME="${SUNSHINE_STATE_DIR}/home"
SUNSHINE_CONFIG_HOME="${SUNSHINE_STATE_DIR}/xdg-config"
SUNSHINE_DATA_HOME="${SUNSHINE_STATE_DIR}/xdg-data"
SUNSHINE_CONFIG_DIR="${SUNSHINE_CONFIG_HOME}/sunshine"
mkdir -p "$GAMER_HOME" "$SUNSHINE_STATE_DIR" "$SUNSHINE_HOME/.config" "$SUNSHINE_CONFIG_DIR" "$SUNSHINE_DATA_HOME"
if [ ! -e "${SUNSHINE_HOME}/.config/sunshine" ]; then
    ln -s "$SUNSHINE_CONFIG_DIR" "${SUNSHINE_HOME}/.config/sunshine"
fi

if ! id -u "$GAMING_USER" >/dev/null 2>&1; then
    existing="$(getent passwd "$GAMING_UID" | cut -d: -f1)"
    if [ -z "$existing" ]; then
        echo "gaming image has no account for uid ${GAMING_UID}; bake the session user into the image" >&2
        exit 1
    fi
    # Ubuntu bases already provide uid 1000 as `ubuntu`. Reuse it instead of
    # renaming accounts every time the supervised backend starts. HOME is
    # supplied explicitly below, so the passwd entry does not need mutation.
    GAMING_USER="$existing"
fi
GAMING_UID="$(id -u "$GAMING_USER")"
GAMING_GID="$(id -g "$GAMING_USER")"

# Pass host device gids directly to setpriv. This avoids groupadd/usermod races
# against /etc/.pwd.lock on every supervised Sunshine restart while retaining
# access to DRM and dynamically-created Sunshine input devices.
SESSION_SUPPLEMENTARY_GIDS="$GAMING_GID"
append_session_gid() {
    case ",${SESSION_SUPPLEMENTARY_GIDS}," in
        *",$1,"*) ;;
        *) SESSION_SUPPLEMENTARY_GIDS="${SESSION_SUPPLEMENTARY_GIDS},$1" ;;
    esac
}
for dev in /dev/dri/renderD* /dev/dri/card*; do
    [ -e "$dev" ] || continue
    gid="$(stat -c %g "$dev")"
    append_session_gid "$gid"
done
# Input access for the non-root compositor: Sunshine creates virtual
# keyboard/mouse/gamepad devices through /dev/uinput, then sway/libinput
# consumes the resulting /dev/input/event* devices as $GAMING_USER.
for dev in /dev/input/event* /dev/input/js*; do
    [ -e "$dev" ] || continue
    gid="$(stat -c %g "$dev")"
    append_session_gid "$gid"
done
# Own the persistent state. Top-level dirs only — recursing into a multi-100GB
# game library on every start would take minutes.
chown "$GAMING_USER:$GAMING_GID" "$GAMING_STATE_DIR" "$GAMER_HOME" "$SUNSHINE_STATE_DIR" 2>/dev/null || true

# Sunshine runs as root so it can inject virtual input devices, but its default
# config home would be pod-local /root/.config/sunshine. Keep the root-run
# Sunshine credentials on the gaming hostPath so Moonlight/Steam Deck clients
# do not see a new host certificate after every runtime pod recreation.
if [ ! -d "${SUNSHINE_CONFIG_DIR}/credentials" ] && [ -d /root/.config/sunshine/credentials ]; then
    cp -a /root/.config/sunshine/credentials "$SUNSHINE_CONFIG_DIR/"
fi

# ── Headless wlroots session (no physical display / HDMI dummy) ────────────────
export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/tmp/xdg-runtime}"
mkdir -p "$XDG_RUNTIME_DIR"
chown "$GAMING_USER:$GAMING_GID" "$XDG_RUNTIME_DIR" && chmod 700 "$XDG_RUNTIME_DIR"
# A container restart, or a supervised restart of this script, keeps /tmp, so
# the previous session's sockets are still here. Left in place, the wait loops
# below find the old PipeWire and Wayland sockets and return at once, sway
# takes the next free display name, and Sunshine starts against a dead
# compositor with no display and no encoder (seen 2026-12-31 after a
# `docker restart`). Nothing of this session exists yet, so anything found
# here is stale.
rm -rf "${XDG_RUNTIME_DIR}"/wayland-* "${XDG_RUNTIME_DIR}"/sway-ipc.*.sock \
    "${XDG_RUNTIME_DIR}"/pipewire-* "${XDG_RUNTIME_DIR}/pulse" "${XDG_RUNTIME_DIR}/bus"
# Same for Xwayland's display lock: steam-app.sh below assumes DISPLAY=:0, and
# a lock left by the previous session can push the new Xwayland to :1.
if ! pgrep -x Xwayland >/dev/null 2>&1; then
    rm -f /tmp/.X0-lock /tmp/.X11-unix/X0
fi
# Headless renders the virtual display; libinput is required for Moonlight
# controller/keyboard/mouse events that Sunshine injects through uinput.
export WLR_BACKENDS="${WLR_BACKENDS:-headless,libinput}"
# Do not set WLR_LIBINPUT_NO_DEVICES here. In the Ubuntu 24.04 wlroots build
# used by Sway 1.9, setting it kept the backend alive but prevented Sunshine's
# uinput devices from being added to the Sway seat.
export LIBSEAT_BACKEND=noop
export WLR_NO_HARDWARE_CURSORS=1
export WLR_RENDERER="${WLR_RENDERER:-vulkan}"
export WAYLAND_DISPLAY="${WAYLAND_DISPLAY:-wayland-1}"

GAMING_RES="${GAMING_RESOLUTION:-1920x1080}"
GAMING_FPS="${GAMING_FPS:-60}"
# Match the headless output to each connecting Moonlight client (e.g. a Mac on a
# 3440x1440 21:9 ultrawide) instead of a single fixed mode: Sunshine exports the
# client's requested WIDTH/HEIGHT/FPS into a global_prep_cmd, which resizes the
# sway output when the client launches an app (see below). The
# ${GAMING_RES}@${GAMING_FPS} values above are the mode the session starts in.
# Set GAMING_DYNAMIC_RESOLUTION=false to pin the base mode for every client.
GAMING_DYNAMIC_RESOLUTION="${GAMING_DYNAMIC_RESOLUTION:-true}"
# What quitting the app does to the output:
#   keep (default) - leave it at the last client's mode. The apps are detached,
#                    so a running game outlives the quit; shrinking the display
#                    under it makes the game save the smaller resolution.
#   base           - revert to ${GAMING_RES}@${GAMING_FPS}.
# Any other value behaves as keep.
GAMING_RESOLUTION_ON_QUIT="${GAMING_RESOLUTION_ON_QUIT:-keep}"
[ "$GAMING_RESOLUTION_ON_QUIT" = "base" ] || GAMING_RESOLUTION_ON_QUIT=keep

# Steam launcher (steam-installer puts it in /usr/games, often not on PATH).
STEAM_BIN="$(command -v steam || true)"
[ -z "$STEAM_BIN" ] && [ -x /usr/games/steam ] && STEAM_BIN=/usr/games/steam

# Debian's steam launcher gates its first-run bootstrap on a zenity
# Install/Cancel question (--default-cancel, no env override) — on a headless
# host nobody clicks it and the client never downloads. Shim just that dialog
# to "Install"; every other zenity call passes through to the real binary.
SHIM_DIR="${XDG_RUNTIME_DIR}/shim"
mkdir -p "$SHIM_DIR"
cat > "$SHIM_DIR/zenity" <<'SH'
#!/bin/bash
for a in "$@"; do case "$a" in "--title=Steam installer") exit 0;; esac; done
exec /usr/bin/zenity "$@"
SH
chmod 755 "$SHIM_DIR/zenity"

# Run a command as the session user. Overrides the pod's inference-cache XDG_*
# env — Steam state must land in the persistent $GAMER_HOME, not the
# compile-cache hostPath the runtime profile points XDG_CACHE_HOME at.
GAMER_ENV=(
    HOME="$GAMER_HOME" USER="$GAMING_USER" LOGNAME="$GAMING_USER"
    PATH="$SHIM_DIR:$PATH:/usr/games"
    XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR"
    XDG_CACHE_HOME="$GAMER_HOME/.cache"
    XDG_CONFIG_HOME="$GAMER_HOME/.config"
    XDG_DATA_HOME="$GAMER_HOME/.local/share"
    PIPEWIRE_RUNTIME_DIR="$XDG_RUNTIME_DIR"
    PULSE_RUNTIME_PATH="$XDG_RUNTIME_DIR/pulse"
    PULSE_SERVER="unix:$XDG_RUNTIME_DIR/pulse/native"
    DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"
)
as_gamer() {
    setpriv --reuid "$GAMING_UID" --regid "$GAMING_GID" \
        --groups "$SESSION_SUPPLEMENTARY_GIDS" \
        env "${GAMER_ENV[@]}" "$@"
}

# Generate a minimal sway config: Xwayland for Steam, one headless output at
# the base mode, and the session autostart (Steam unless overridden). Use
# `mode --custom` so exotic modelines (e.g. 3440x1440@120 21:9 ultrawide) are
# forced onto the headless output, which advertises no modes of its own; the
# global_prep_cmd below overrides this per connecting client.
SWAY_CONFIG="${XDG_RUNTIME_DIR}/sway.config"
{
    echo "xwayland enable"
    echo "output HEADLESS-1 mode --custom ${GAMING_RES}@${GAMING_FPS}Hz"
    echo "output HEADLESS-1 background #101014 solid_color"
    # Proton/Xwayland game windows (class steam_app_<appid>) must take over
    # fullscreen from Steam Big Picture: sway keeps an existing fullscreen
    # container (Big Picture) on top of new windows, so without this rule the
    # game renders hidden while Sunshine keeps streaming Big Picture.
    echo 'for_window [class="^steam_app_"] focus, fullscreen enable'
    if [ -n "${GAMING_LAUNCH_CMD:-}" ]; then
        echo "exec ${GAMING_LAUNCH_CMD}"
    elif [ "${GAMING_STEAM_AUTOSTART:-true}" = "true" ] && [ -n "$STEAM_BIN" ]; then
        # First run bootstraps the client into $GAMER_HOME (one-time ~400MB
        # download), then shows the login window; the account session persists
        # on the gaming volume so login is a one-time step.
        echo "exec ${STEAM_BIN}"
    fi
} > "$SWAY_CONFIG"
chown "$GAMING_USER:$GAMING_GID" "$SWAY_CONFIG"

# Run one audio daemon as the session user with room to schedule its data
# threads realtime. PipeWire asks for SCHED_FIFO; with no RealtimeKit in the
# container it can only get it through RLIMIT_RTPRIO, which is 0 by default,
# so it logs "Realtime scheduling disabled" and runs the graph at ordinary
# priority. On 2026-12-31 that showed as buffer errors on the game's and
# Sunshine's audio streams under a 4K session. Raising the limits is
# best-effort (it needs CAP_SYS_RESOURCE) and applies to that daemon only.
# GAMING_AUDIO_RTPRIO=0 keeps the default limits. Call it in the background
# only: it changes the calling shell's limits and then replaces it.
GAMING_AUDIO_RTPRIO="${GAMING_AUDIO_RTPRIO:-20}"
as_gamer_audio() {
    case "$GAMING_AUDIO_RTPRIO" in
        ''|0|*[!0-9]*) ;;
        *)
            ulimit -r "$GAMING_AUDIO_RTPRIO" 2>/dev/null ||
                echo "warning: could not raise RLIMIT_RTPRIO for $1; it runs without realtime scheduling" >&2
            # Nice down to -11, which PipeWire also asks for.
            ulimit -e 31 2>/dev/null || true
            ;;
    esac
    exec setpriv --reuid "$GAMING_UID" --regid "$GAMING_GID" \
        --groups "$SESSION_SUPPLEMENTARY_GIDS" \
        env "${GAMER_ENV[@]}" "$@"
}

cleanup() {
    [ -n "${SUNSHINE_PID:-}" ] && kill "$SUNSHINE_PID" 2>/dev/null || true
    [ -n "${SWAY_PID:-}" ] && kill "$SWAY_PID" 2>/dev/null || true
    [ -n "${WIREPLUMBER_PID:-}" ] && kill "$WIREPLUMBER_PID" 2>/dev/null || true
    [ -n "${PIPEWIRE_PULSE_PID:-}" ] && kill "$PIPEWIRE_PULSE_PID" 2>/dev/null || true
    [ -n "${PIPEWIRE_PID:-}" ] && kill "$PIPEWIRE_PID" 2>/dev/null || true
    [ -n "${DBUS_PID:-}" ] && kill "$DBUS_PID" 2>/dev/null || true
}
trap cleanup EXIT

# Session bus + audio (game audio streamed to Moonlight), all as the session
# user so Steam can reach the sockets directly.
as_gamer dbus-daemon --session --address="unix:path=$XDG_RUNTIME_DIR/bus" --fork --nopidfile 2>/dev/null || true
# Start the audio stack in order. WirePlumber is the session manager: started
# before PipeWire's sockets exist it exits, and without it nothing links a
# game's audio stream to Sunshine's sink (video streams, the game is silent).
as_gamer_audio pipewire >"${XDG_RUNTIME_DIR}/pipewire.log" 2>&1 &
PIPEWIRE_PID=$!
for _ in $(seq 1 50); do
    [ -S "${XDG_RUNTIME_DIR}/pipewire-0" ] && break
    sleep 0.1
done
as_gamer_audio pipewire-pulse >"${XDG_RUNTIME_DIR}/pipewire-pulse.log" 2>&1 &
PIPEWIRE_PULSE_PID=$!
for _ in $(seq 1 50); do
    [ -S "${XDG_RUNTIME_DIR}/pulse/native" ] && break
    sleep 0.1
done
as_gamer_audio wireplumber >"${XDG_RUNTIME_DIR}/wireplumber.log" 2>&1 &
WIREPLUMBER_PID=$!
sleep 1
if ! kill -0 "$WIREPLUMBER_PID" 2>/dev/null; then
    echo "warning: wireplumber exited early; game audio may not reach the stream (see ${XDG_RUNTIME_DIR}/wireplumber.log)" >&2
fi

# >>> sunshine-audio helpers (exercised by backend/sunshine_script_test.go)
# Succeeds when `pactl list short sinks` on stdin has a sink whose name is
# exactly $1. The earlier lookup read `wpctl status` and took the first
# "<number>." on any line naming the sink; before Sunshine has created its
# sinks the only such line is the saved default under Settings
# ("0. Audio/Sink  <name>"), so it ran `wpctl set-default 0`, which fails and
# prints wpctl's usage, on every poll.
pulse_has_sink() {
    awk -F'\t' -v name="$1" '$2 == name { found = 1 } END { exit !found }'
}
# Succeeds when $1 is one of the sinks Sunshine creates for its clients.
is_sunshine_sink() {
    case "$1" in
        sink-sunshine-stereo|sink-sunshine-surround51|sink-sunshine-surround71) return 0 ;;
        *) return 1 ;;
    esac
}
# <<< sunshine-audio helpers

# Make one of Sunshine's sinks the session default once Sunshine has created
# them, so a game that opens the default device plays into the stream.
# Best-effort: Sunshine creates its sinks when the first client connects and
# makes the one matching that client's channel count the default itself, and
# it records from that one. So a default that is already one of Sunshine's
# sinks is left alone: moving it to another layout's sink would send the game
# to a sink Sunshine is not recording. On a host nobody has connected to yet
# this times out and only says so.
select_sunshine_audio_sink() {
    local sink_name current
    for _ in $(seq 1 60); do
        current="$(as_gamer pactl get-default-sink 2>/dev/null || true)"
        if is_sunshine_sink "$current"; then
            echo "Sunshine audio sink already selected: ${current}"
            return 0
        fi
        for sink_name in sink-sunshine-stereo sink-sunshine-surround51 sink-sunshine-surround71; do
            if as_gamer pactl list short sinks 2>/dev/null | pulse_has_sink "$sink_name" &&
                as_gamer pactl set-default-sink "$sink_name" >/dev/null 2>&1; then
                echo "selected Sunshine audio sink: ${sink_name}"
                return 0
            fi
        done
        sleep 0.5
    done
    echo "note: Sunshine has not created its audio sinks yet; it does so, and selects one, when the first client connects" >&2
    return 1
}

# mDNS so Moonlight auto-discovers the host on the LAN (requires hostNetwork,
# Slice 4). Best-effort: without it, pair Moonlight by IP instead.
(dbus-daemon --system --fork 2>/dev/null; avahi-daemon --daemonize --no-drop-root 2>/dev/null) || true

# Headless GPU compositor, rendering on the pinned dGPU. The exported WLR_*/
# WAYLAND_DISPLAY vars flow through as_gamer's env(1) into the session.
as_gamer sway -c "$SWAY_CONFIG" &
SWAY_PID=$!

# Wait for the Wayland socket before starting Sunshine.
for _ in $(seq 1 30); do
    [ -S "${XDG_RUNTIME_DIR}/${WAYLAND_DISPLAY}" ] && break
    sleep 1
done

# Sunshine host. Pin the encoder to the dGPU; capture the wlroots output.
# Config, pairing state, and the app list persist under SUNSHINE_STATE_DIR so
# Moonlight clients stay paired across pod restarts. Moonlight pairs over the
# LAN (47984/47989/48010 TCP, 47998-48010 UDP — exposed by the gaming
# profile's hostNetwork, Slice 4).
SUNSHINE_CONF="${SUNSHINE_CONFIG:-${SUNSHINE_STATE_DIR}/sunshine.conf}"
SUNSHINE_APPS="${SUNSHINE_STATE_DIR}/apps.json"
mkdir -p "$(dirname "$SUNSHINE_CONF")"
[ -f "$SUNSHINE_CONF" ] || : > "$SUNSHINE_CONF"

# >>> sunshine-conf helpers (exercised by backend/sunshine_script_test.go)
# Set one key in sunshine.conf, replacing any earlier line for it and leaving
# every other line as the operator or the web UI saved it.
set_sunshine_conf() {
    local key="$1" value="$2" tmp
    tmp="$(mktemp)"
    grep -vE "^[[:space:]]*${key}[[:space:]]*=" "$SUNSHINE_CONF" > "$tmp" || true
    printf '%s = %s\n' "$key" "$value" >> "$tmp"
    cat "$tmp" > "$SUNSHINE_CONF"
    rm -f "$tmp"
}

# Remove an audio_sink line that names one of Sunshine's own virtual sinks
# (sink-sunshine-stereo, -surround51, -surround71). Sunshine makes the sink
# matching the client's channel count the default, so games play into that
# one, but with audio_sink set it records from the named sink whatever the
# client asked for: a conf pinned to the 5.1 sink streams silence to every
# stereo client. An audio_sink naming any other device is the operator's
# choice and stays. Prints the removed value.
drop_sunshine_virtual_sink_pin() {
    local pinned tmp
    pinned="$(sed -n -E 's/^[[:space:]]*audio_sink[[:space:]]*=[[:space:]]*(sink-sunshine-[A-Za-z0-9]+)[[:space:]]*$/\1/p' "$SUNSHINE_CONF" | tail -n 1)"
    [ -n "$pinned" ] || return 0
    tmp="$(mktemp)"
    grep -vE '^[[:space:]]*audio_sink[[:space:]]*=[[:space:]]*sink-sunshine-[A-Za-z0-9]+[[:space:]]*$' "$SUNSHINE_CONF" > "$tmp" || true
    cat "$tmp" > "$SUNSHINE_CONF"
    rm -f "$tmp"
    printf '%s\n' "$pinned"
}

# Origins the web UI is opened from. Sunshine 2026.516 and later refuse the
# web UI's state-changing calls (entering a pairing PIN, saving settings,
# setting the password) from any origin that is not localhost unless it is
# listed in csrf_allowed_origins, and the UI on a headless host is only ever
# opened from another machine. GAMING_WEBUI_ORIGINS (comma-separated
# https:// origins) overrides the list; by default it is the host's name,
# its .local name and its IPv4 addresses. Prints nothing when none is found.
sunshine_webui_origins() {
    if [ -n "${GAMING_WEBUI_ORIGINS:-}" ]; then
        printf '%s\n' "$GAMING_WEBUI_ORIGINS"
        return 0
    fi
    local name addr origins=""
    name="$(hostname 2>/dev/null | tr '[:upper:]' '[:lower:]')"
    if [ -n "$name" ]; then
        origins="https://${name},https://${name%%.*}.local"
    fi
    for addr in $(hostname -I 2>/dev/null); do
        case "$addr" in
            *:*|127.*) continue ;;
        esac
        origins="${origins:+${origins},}https://${addr}"
    done
    printf '%s\n' "$origins"
}

# Print "enabled" or "disabled" for an on/off setting given as $1, or the
# default $2 when $1 is empty or not an on/off word.
sunshine_switch() {
    case "$(printf '%s' "${1:-}" | tr '[:upper:]' '[:lower:]')" in
        enabled|true|on|yes|1) echo enabled ;;
        disabled|false|off|no|0) echo disabled ;;
        *) echo "$2" ;;
    esac
}
# <<< sunshine-conf helpers

# Keys this host cannot stream without are set on every start, so a conf that
# persisted from an older image or was saved without them cannot drift:
#   - encoder: Sunshine 2026.914 probes Vulkan encode before VA-API when no
#     encoder is named; this host is validated on VA-API only.
#   - adapter_name / capture: the dGPU render node and the wlroots capture.
#   - file_state / file_apps: pairing state and the app list on the gaming
#     volume.
#   - vaapi_strict_rc_buffer: on an AMD card Sunshine's H.264 and HEVC rate
#     control otherwise works over a one-second buffer, so a scene change can
#     produce a frame 10 to 35 times the average size. Sunshine sends such a
#     frame without error correction ("Skipping FEC for abnormally large
#     encoded frame"), and one lost packet then costs the whole frame. On
#     this host a two-hour 4K stream without the setting logged 25 such
#     frames; about eight hours of streams with it logged 7, five of them
#     in the seconds after a connect or a mode switch (2026-12-31 to
#     2027-01-02). The cost is lower quality for a moment after a scene
#     change; GAMING_VAAPI_STRICT_RC_BUFFER=disabled goes back to the
#     one-second buffer.
#   - upnp: off, so Sunshine never asks the router to forward its ports from
#     the internet, whatever an earlier conf saved. Streaming is for clients
#     on the LAN; GAMING_UPNP=enabled hands the choice back to the operator.
set_sunshine_conf adapter_name "$GAMING_RENDER_NODE"
set_sunshine_conf encoder vaapi
set_sunshine_conf capture wlr
set_sunshine_conf file_state "${SUNSHINE_STATE_DIR}/sunshine_state.json"
set_sunshine_conf file_apps "$SUNSHINE_APPS"
set_sunshine_conf vaapi_strict_rc_buffer "$(sunshine_switch "${GAMING_VAAPI_STRICT_RC_BUFFER:-}" enabled)"
set_sunshine_conf upnp "$(sunshine_switch "${GAMING_UPNP:-}" disabled)"
# Audio: let Sunshine record from the sink it selects for each client.
UNPINNED_SINK="$(drop_sunshine_virtual_sink_pin)"
if [ -n "$UNPINNED_SINK" ]; then
    echo "removed audio_sink = ${UNPINNED_SINK} from $(basename "$SUNSHINE_CONF"): Sunshine records from the sink it selects per client"
fi
WEBUI_ORIGINS="$(sunshine_webui_origins)"
if [ -n "$WEBUI_ORIGINS" ]; then
    # Sunshine builds before 2026.516 do not know the key and ignore it.
    set_sunshine_conf csrf_allowed_origins "$WEBUI_ORIGINS"
fi

# Per-client resolution: match the headless sway output to whatever the
# Moonlight client requests (a Mac on a 3440x1440 21:9 ultrawide, a 1080p TV, a
# 1280x800 Steam Deck) so no client is letter/pillar-boxed. Sunshine runs this
# helper as a global_prep_cmd, exporting SUNSHINE_CLIENT_WIDTH/HEIGHT/FPS when
# a client launches an app ("do") and again when the app is quit ("undo").
# Undo leaves the output alone unless GAMING_RESOLUTION_ON_QUIT=base, which
# reverts it to the base mode. Sunshine runs neither when a client disconnects
# or resumes a running app, so a client that reconnects at another resolution
# keeps the mode of the launch until the app is quit from Moonlight and
# launched again (see the runbook). The helper is regenerated every start so
# script updates ship with the image, and is best-effort — a failed resize
# leaves the output at its current mode rather than aborting the stream.
RESIZE_HELPER="${SUNSHINE_STATE_DIR}/sunshine-resize.sh"
if [ "$GAMING_DYNAMIC_RESOLUTION" = "true" ]; then
    {
        echo "#!/bin/bash"
        echo "BASE_RES=\"${GAMING_RES}\""
        echo "BASE_FPS=\"${GAMING_FPS}\""
        echo "ON_QUIT=\"${GAMING_RESOLUTION_ON_QUIT}\""
        echo "OUTPUT=\"HEADLESS-1\""
        cat <<'RESIZE_BODY'
# Generated by sunshine-headless.sh — resizes the headless sway output to the
# connecting Moonlight client. Runs as Sunshine's user (root), reaching the
# gamer session's sway IPC socket by globbing XDG_RUNTIME_DIR (root bypasses the
# socket owner perms). Every path exits 0: a resize failure must not kill a
# stream, the output just keeps its current mode.
MAX_W=3840
MAX_H=2160
log() { echo "[sunshine-resize] $*" >&2; }

if [ "${1:-}" = "--undo" ] && [ "$ON_QUIT" != "base" ]; then
    log "app quit; keeping current mode on $OUTPUT"
    exit 0
fi

sock=""
for s in "${XDG_RUNTIME_DIR:-/tmp/xdg-runtime}"/sway-ipc.*.sock; do
    [ -S "$s" ] && sock="$s" && break
done
if [ -z "$sock" ]; then
    log "no sway IPC socket under ${XDG_RUNTIME_DIR:-/tmp/xdg-runtime}; keeping current mode"
    exit 0
fi

set_mode() {
    # `--` stops swaymsg's own getopt from eating `--custom` as a flag before it
    # reaches the sway command parser (verified: without it swaymsg errors out).
    if swaymsg -s "$sock" -- output "$OUTPUT" mode --custom "${1}x${2}@${3}Hz" >/dev/null 2>&1; then
        log "set $OUTPUT -> ${1}x${2}@${3}Hz"
    else
        log "swaymsg failed for ${1}x${2}@${3}Hz; client keeps current mode"
    fi
}

if [ "${1:-}" = "--undo" ]; then
    set_mode "${BASE_RES%x*}" "${BASE_RES#*x}" "$BASE_FPS"
    exit 0
fi

W="${SUNSHINE_CLIENT_WIDTH:-}"
H="${SUNSHINE_CLIENT_HEIGHT:-}"
F="${SUNSHINE_CLIENT_FPS:-$BASE_FPS}"
# Integers only, within sane caps — a bogus client value must not wedge the
# compositor, so leave the output at its current mode instead of setting it.
case "$W" in ''|*[!0-9]*) log "invalid client width '$W'; keeping current mode"; exit 0;; esac
case "$H" in ''|*[!0-9]*) log "invalid client height '$H'; keeping current mode"; exit 0;; esac
case "$F" in ''|*[!0-9]*) F="$BASE_FPS";; esac
if [ "$W" -lt 640 ] || [ "$H" -lt 480 ] || [ "$W" -gt "$MAX_W" ] || [ "$H" -gt "$MAX_H" ]; then
    log "client resolution ${W}x${H} out of range; keeping current mode"
    exit 0
fi
set_mode "$W" "$H" "$F"
exit 0
RESIZE_BODY
    } > "$RESIZE_HELPER"
    chmod +x "$RESIZE_HELPER"
    # Wire the helper into Sunshine. (Re)write the global_prep_cmd when it is
    # absent, an empty placeholder, or already ours; preserve a real
    # operator-authored one (a non-empty "do" pointing elsewhere). Sunshine
    # writes an empty `[{"do":"","undo":""}]` line whenever settings are saved
    # via the web UI, so a plain "does a global_prep_cmd line exist" guard would
    # wrongly skip wiring on a persisted conf — key off the actual "do" value.
    # "|| true": with no such line (a fresh conf) grep exits 1, and under
    # "set -o pipefail" the failed assignment would end this script.
    existing_do=$(grep -oE '"do":"[^"]*"' "$SUNSHINE_CONF" 2>/dev/null | head -1 | sed 's/^"do":"//; s/"$//' || true)
    if [ -z "$existing_do" ] || [ "$existing_do" = "$RESIZE_HELPER" ]; then
        sed -i -E '/^[[:space:]]*global_prep_cmd/d' "$SUNSHINE_CONF"
        echo "global_prep_cmd = [{\"do\":\"${RESIZE_HELPER}\",\"undo\":\"${RESIZE_HELPER} --undo\"}]" >> "$SUNSHINE_CONF"
    fi
elif [ -f "$SUNSHINE_CONF" ]; then
    # Dynamic resolution disabled: drop the global_prep_cmd we manage (matched by
    # the helper path) so the base mode pins for every client, even on a conf
    # that persisted one from an earlier dynamic=true run. An operator-authored
    # prep cmd on a different path is left untouched.
    sed -i '\#global_prep_cmd.*sunshine-resize\.sh#d' "$SUNSHINE_CONF"
fi

# Steam app entry: Sunshine spawns app commands as its own user (root), so the
# wrapper re-enters the gamer session with the session's own uid, gid and
# group list. --init-groups would rebuild the groups from the container's
# /etc/group and drop the host device gids, and Steam could not open Sunshine's
# virtual gamepads. Regenerated every start (env and gids may move);
# apps.json is generated once and then user-editable via the Sunshine web UI.
STEAM_APP_SH="${SUNSHINE_STATE_DIR}/steam-app.sh"
if [ -n "$STEAM_BIN" ]; then
    {
        echo "#!/bin/bash"
        echo "exec setpriv --reuid ${GAMING_UID} --regid ${GAMING_GID} \\"
        echo "  --groups ${SESSION_SUPPLEMENTARY_GIDS} \\"
        echo "  env ${GAMER_ENV[*]} DISPLAY=:0 \\"
        echo "  ${STEAM_BIN} steam://open/bigpicture"
    } > "$STEAM_APP_SH"
    chmod +x "$STEAM_APP_SH"
fi
if [ ! -f "$SUNSHINE_APPS" ]; then
    if [ -n "$STEAM_BIN" ]; then
        cat > "$SUNSHINE_APPS" <<EOF
{
  "env": {},
  "apps": [
    { "name": "Desktop", "image-path": "desktop" },
    { "name": "Steam Big Picture", "detached": ["${STEAM_APP_SH}"], "image-path": "steam" }
  ]
}
EOF
    else
        echo '{ "env": {}, "apps": [ { "name": "Desktop", "image-path": "desktop" } ] }' > "$SUNSHINE_APPS"
    fi
fi

# ── Retro app (emulation frontend) ────────────────────────────────────────────
# A second couch app beside Steam Big Picture: an emulation frontend (ES-DE, or
# RetroDECK, which wraps it) started in the gamer session. The image does not
# have to carry one: the entry appears only when a frontend is found, so this
# whole section does nothing on a host without one.
#   GAMING_RETRO=auto|off     off never adds the app (default auto)
#   GAMING_RETRO_CMD=...      the frontend command, when the search below is
#                             not wanted (split on spaces)
#   GAMING_EMULATION_DIR=...  the library (default ${GAMING_STATE_DIR}/emulation)
# apps.json is written once and then belongs to the owner (the Sunshine web UI
# edits it), so the app is merged into the existing file by name and never
# replaces or reorders what is there. Deleting the entry in the web UI brings
# it back on the next start; GAMING_RETRO=off is how to keep it out.
# >>> sunshine-apps helpers (exercised by backend/sunshine_script_test.go)
# retro_frontend_cmd prints the command that starts the emulation frontend,
# or nothing when there is none. First match wins: the operator's command, a
# RetroDECK Flatpak installed for the gamer or system-wide, an ES-DE install
# baked into the image, an ES-DE AppImage dropped into the library.
retro_frontend_cmd() {
    local home="${GAMER_HOME:-}" dir="${GAMING_EMULATION_DIR:-}" image
    if [ -n "${GAMING_RETRO_CMD:-}" ]; then
        echo "$GAMING_RETRO_CMD"
        return 0
    fi
    if command -v flatpak >/dev/null 2>&1 &&
        { [ -d "${home}/.local/share/flatpak/app/net.retrodeck.retrodeck" ] ||
            [ -d /var/lib/flatpak/app/net.retrodeck.retrodeck ]; }; then
        echo "flatpak run net.retrodeck.retrodeck"
        return 0
    fi
    if [ -x /opt/emulation/es-de/AppRun ]; then
        echo /opt/emulation/es-de/AppRun
        return 0
    fi
    for image in "$dir"/ES-DE*.AppImage; do
        if [ -x "$image" ]; then
            # Run extracted: the container has no FUSE device for the mount.
            echo "env APPIMAGE_EXTRACT_AND_RUN=1 $image"
            return 0
        fi
    done
    return 0
}

# ensure_sunshine_app NAME COMMAND [IMAGE] adds a detached app to apps.json
# unless one of that name is already there. An apps.json that does not parse
# is left exactly as it is.
ensure_sunshine_app() {
    local name="$1" cmd="$2" image="${3:-}" tmp="${SUNSHINE_APPS}.new"
    [ -f "$SUNSHINE_APPS" ] || return 0
    if ! command -v jq >/dev/null 2>&1 || ! jq -e . "$SUNSHINE_APPS" >/dev/null 2>&1; then
        echo "warning: could not read ${SUNSHINE_APPS}; app '${name}' not added" >&2
        return 0
    fi
    if jq -e --arg n "$name" '(.apps // []) | any(.name == $n)' "$SUNSHINE_APPS" >/dev/null; then
        return 0
    fi
    if jq --arg n "$name" --arg c "$cmd" --arg i "$image" \
        '.apps = ((.apps // []) + [{name: $n, detached: [$c]} + (if $i == "" then {} else {"image-path": $i} end)])' \
        "$SUNSHINE_APPS" > "$tmp" && cat "$tmp" > "$SUNSHINE_APPS"; then
        echo "added Sunshine app: ${name}"
    else
        echo "warning: could not add app '${name}' to ${SUNSHINE_APPS}" >&2
    fi
    rm -f "$tmp"
}
# <<< sunshine-apps helpers

GAMING_EMULATION_DIR="${GAMING_EMULATION_DIR:-${GAMING_STATE_DIR}/emulation}"
RETRO_APP_SH="${SUNSHINE_STATE_DIR}/retro-app.sh"
RETRO_CMD=""
case "$(printf '%s' "${GAMING_RETRO:-auto}" | tr '[:upper:]' '[:lower:]')" in
    off|false|no|0|disabled) ;;
    *) RETRO_CMD="$(retro_frontend_cmd)" ;;
esac
if [ -n "$RETRO_CMD" ]; then
    # The library tree every frontend here expects (ES-DE's layout). Created
    # once, owned by the gamer; the owner's own game and BIOS files go in it.
    for sub in roms bios saves states; do
        [ -d "${GAMING_EMULATION_DIR}/${sub}" ] ||
            install -d -o "$GAMING_UID" -g "$GAMING_GID" "${GAMING_EMULATION_DIR}/${sub}" ||
            echo "warning: could not create ${GAMING_EMULATION_DIR}/${sub}" >&2
    done
    # A library on its own disk arrives as a bind mount whose root the
    # container runtime created as root. The frontend keeps its own folders
    # beside roms/, so the root itself goes to the gamer; its contents are the
    # owner's and are not touched.
    [ "$(stat -c %u "$GAMING_EMULATION_DIR" 2>/dev/null || true)" = "$GAMING_UID" ] ||
        chown "${GAMING_UID}:${GAMING_GID}" "$GAMING_EMULATION_DIR" ||
        echo "warning: ${GAMING_EMULATION_DIR} is not writable by ${GAMING_USER:-the gamer}" >&2
    # Same re-entry as steam-app.sh: the session's uid, gid and group list, so
    # the frontend and every emulator it starts can open Sunshine's gamepads.
    {
        echo "#!/bin/bash"
        echo "exec setpriv --reuid ${GAMING_UID} --regid ${GAMING_GID} \\"
        echo "  --groups ${SESSION_SUPPLEMENTARY_GIDS} \\"
        echo "  env ${GAMER_ENV[*]} DISPLAY=:0 FLEXINFER_EMULATION_DIR=${GAMING_EMULATION_DIR} \\"
        echo "  ${RETRO_CMD}"
    } > "$RETRO_APP_SH"
    chmod +x "$RETRO_APP_SH"
    ensure_sunshine_app "Retro" "$RETRO_APP_SH"
    echo "retro frontend: ${RETRO_CMD} (library ${GAMING_EMULATION_DIR})"
fi

# Sunshine asks for a higher scheduling priority for its capture, encode and
# audio threads (nice -10 and -15), but only after it has dropped its
# capabilities, so every request failed with "setpriority failed ...
# Permission denied" and the stream competed with other work on the host at
# ordinary priority. RLIMIT_NICE allows a lower nice value without the
# capability: a limit of L allows nice down to 20-L. Raising it is best-effort
# (it needs CAP_SYS_RESOURCE) and is done in a subshell, so it applies to
# Sunshine only. GAMING_SUNSHINE_NICE_LIMIT=0 keeps the default limit.
GAMING_SUNSHINE_NICE_LIMIT="${GAMING_SUNSHINE_NICE_LIMIT:-35}"
(
    case "$GAMING_SUNSHINE_NICE_LIMIT" in
        ''|0|*[!0-9]*) ;;
        *)
            ulimit -e "$GAMING_SUNSHINE_NICE_LIMIT" 2>/dev/null ||
                echo "warning: could not raise RLIMIT_NICE; Sunshine's threads run at ordinary priority" >&2
            ;;
    esac
    exec env PULSE_SERVER="unix:${XDG_RUNTIME_DIR}/pulse/native" \
        HOME="$SUNSHINE_HOME" \
        XDG_CONFIG_HOME="$SUNSHINE_CONFIG_HOME" \
        XDG_DATA_HOME="$SUNSHINE_DATA_HOME" \
        sunshine "$SUNSHINE_CONF"
) &
SUNSHINE_PID=$!
(select_sunshine_audio_sink || true) &
wait "$SUNSHINE_PID"
