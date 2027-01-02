package backend

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSunshineHeadlessPersistsCredentials(t *testing.T) {
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatal(err)
	}

	text := string(script)
	required := []string{
		`SUNSHINE_CONFIG_HOME="${SUNSHINE_STATE_DIR}/xdg-config"`,
		`SUNSHINE_CONFIG_DIR="${SUNSHINE_CONFIG_HOME}/sunshine"`,
		`ln -s "$SUNSHINE_CONFIG_DIR" "${SUNSHINE_HOME}/.config/sunshine"`,
		`"${SUNSHINE_CONFIG_DIR}/credentials"`,
		`XDG_CONFIG_HOME="$SUNSHINE_CONFIG_HOME"`,
		`HOME="$SUNSHINE_HOME"`,
	}
	for _, want := range required {
		if !strings.Contains(text, want) {
			t.Fatalf("sunshine-headless.sh missing %q", want)
		}
	}
}

func TestSunshineHeadlessAvoidsPasswdDatabaseMutation(t *testing.T) {
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatal(err)
	}

	text := string(script)
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		for _, forbidden := range []string{"usermod ", "groupadd "} {
			if strings.HasPrefix(trimmed, forbidden) {
				t.Fatalf("sunshine-headless.sh must not mutate account databases at backend startup: found %q", trimmed)
			}
		}
	}
	for _, required := range []string{
		`existing="$(getent passwd "$GAMING_UID" | cut -d: -f1)"`,
		`GAMING_USER="$existing"`,
		`SESSION_SUPPLEMENTARY_GIDS`,
		`--groups "$SESSION_SUPPLEMENTARY_GIDS"`,
	} {
		if !strings.Contains(text, required) {
			t.Fatalf("sunshine-headless.sh missing restart-safe user contract %q", required)
		}
	}
}

// sunshineConfHelpers returns the conf-helper block of the launch script, so
// the functions can be run on their own under bash.
func sunshineConfHelpers(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatalf("read sunshine-headless.sh: %v", err)
	}
	text := string(script)
	const begin, end = "# >>> sunshine-conf helpers", "# <<< sunshine-conf helpers"
	i, j := strings.Index(text, begin), strings.Index(text, end)
	if i < 0 || j < i {
		t.Fatalf("sunshine-headless.sh is missing the %q ... %q block", begin, end)
	}
	return text[i:j]
}

// runSunshineConfHelpers runs body after the helper block, with conf as
// $SUNSHINE_CONF, and returns stdout.
func runSunshineConfHelpers(t *testing.T, conf, body string, env ...string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	prog := "set -euo pipefail\nSUNSHINE_CONF=" + "'" + conf + "'\n" + sunshineConfHelpers(t) + "\n" + body + "\n"
	cmd := exec.Command(bash, "-c", prog)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helpers failed: %v\n%s", err, out)
	}
	return string(out)
}

func TestSunshineConfSetReplacesOneKeyAndKeepsTheRest(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "sunshine.conf")
	saved := strings.Join([]string{
		"audio_sink = sink-sunshine-surround51",
		"encoder = software",
		"upnp = enabled",
		"  encoder=nvenc",
		`global_prep_cmd = [{"do":"/x/resize.sh","undo":"/x/resize.sh --undo"}]`,
		"",
	}, "\n")
	if err := os.WriteFile(conf, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	runSunshineConfHelpers(t, conf, `
set_sunshine_conf encoder vaapi
set_sunshine_conf adapter_name /dev/dri/renderD128
set_sunshine_conf csrf_allowed_origins "https://host-a,https://192.0.2.10"
set_sunshine_conf encoder vaapi
`)
	got, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"audio_sink = sink-sunshine-surround51",
		"upnp = enabled",
		`global_prep_cmd = [{"do":"/x/resize.sh","undo":"/x/resize.sh --undo"}]`,
		"adapter_name = /dev/dri/renderD128",
		"csrf_allowed_origins = https://host-a,https://192.0.2.10",
		"encoder = vaapi",
		"",
	}, "\n")
	if string(got) != want {
		t.Fatalf("sunshine.conf after set:\n%s\nwant:\n%s", got, want)
	}
}

func TestSunshineWebUIOrigins(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "sunshine.conf")
	// hostname is stubbed: the real one differs per test host, and macOS has
	// no `hostname -I`.
	stub := `
hostname() {
    if [ "${1:-}" = "-I" ]; then
        echo "${FAKE_ADDRS}"
        [ -n "${FAKE_ADDRS}" ]
    else
        echo "${FAKE_NAME}"
    fi
}
`
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{
			name: "name and addresses, lower-cased, IPv6 and loopback left out",
			env:  []string{"FAKE_NAME=Gaming-HOST", "FAKE_ADDRS=192.0.2.10 127.0.0.1 10.42.0.1 fd00::1"},
			want: "https://gaming-host,https://gaming-host.local,https://192.0.2.10,https://10.42.0.1",
		},
		{
			name: "a fully qualified name gives the short .local name",
			env:  []string{"FAKE_NAME=gaming-host.lan", "FAKE_ADDRS=192.0.2.10"},
			want: "https://gaming-host.lan,https://gaming-host.local,https://192.0.2.10",
		},
		{
			name: "no address list still yields the names",
			env:  []string{"FAKE_NAME=gaming-host", "FAKE_ADDRS="},
			want: "https://gaming-host,https://gaming-host.local",
		},
		{
			name: "the override wins",
			env:  []string{"FAKE_NAME=gaming-host", "FAKE_ADDRS=192.0.2.10", "GAMING_WEBUI_ORIGINS=https://play.example"},
			want: "https://play.example",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := tc.env
			if !strings.Contains(strings.Join(env, " "), "GAMING_WEBUI_ORIGINS=") {
				env = append(env, "GAMING_WEBUI_ORIGINS=")
			}
			got := strings.TrimSpace(runSunshineConfHelpers(t, conf, stub+"sunshine_webui_origins", env...))
			if got != tc.want {
				t.Fatalf("origins = %q, want %q", got, tc.want)
			}
		})
	}
}

// The launch script must name the encoder and the web UI origins on every
// start, and must bring the audio session manager up after PipeWire.
// A saved audio_sink that names one of Sunshine's own virtual sinks makes
// Sunshine record from that sink while games play into the sink matching the
// client's channel count: a conf pinned to the 5.1 sink streamed silence to a
// stereo client. The launch script removes that pin and nothing else.
func TestSunshineConfDropsVirtualSinkPin(t *testing.T) {
	for _, tc := range []struct {
		name, saved, want, out string
	}{
		{
			name:  "pinned to the 5.1 sink",
			saved: "audio_sink = sink-sunshine-surround51\nstream_audio = enabled\nupnp = disabled\n",
			want:  "stream_audio = enabled\nupnp = disabled\n",
			out:   "sink-sunshine-surround51",
		},
		{
			name:  "pinned to the stereo sink, odd spacing",
			saved: "upnp = disabled\n  audio_sink=sink-sunshine-stereo  \n",
			want:  "upnp = disabled\n",
			out:   "sink-sunshine-stereo",
		},
		{
			name:  "a real device stays",
			saved: "audio_sink = alsa_output.pci-0000_03_00.1.hdmi-stereo\nupnp = disabled\n",
			want:  "audio_sink = alsa_output.pci-0000_03_00.1.hdmi-stereo\nupnp = disabled\n",
		},
		{
			name:  "virtual_sink and other keys stay",
			saved: "virtual_sink = sink-sunshine-stereo\nencoder = vaapi\n",
			want:  "virtual_sink = sink-sunshine-stereo\nencoder = vaapi\n",
		},
		{name: "empty conf", saved: "", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := filepath.Join(t.TempDir(), "sunshine.conf")
			if err := os.WriteFile(conf, []byte(tc.saved), 0o600); err != nil {
				t.Fatal(err)
			}
			out := runSunshineConfHelpers(t, conf, "drop_sunshine_virtual_sink_pin\ndrop_sunshine_virtual_sink_pin")
			got, err := os.ReadFile(conf)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("sunshine.conf after the drop:\n%q\nwant:\n%q", got, tc.want)
			}
			if strings.TrimSpace(out) != tc.out {
				t.Errorf("printed %q, want %q (and nothing on the second run)", strings.TrimSpace(out), tc.out)
			}
		})
	}
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatalf("read sunshine-headless.sh: %v", err)
	}
	text := string(script)
	after := text[strings.Index(text, "# <<< sunshine-conf helpers"):]
	drop := strings.Index(after, `"$(drop_sunshine_virtual_sink_pin)"`)
	start := strings.Index(after, `sunshine "$SUNSHINE_CONF"`+"\n) &")
	if drop < 0 || start < 0 || drop > start {
		t.Fatalf("sunshine-headless.sh must drop the virtual-sink pin before it starts Sunshine (offsets %d, %d)", drop, start)
	}
}

// The sink helper must leave a default that is already one of Sunshine's
// sinks alone: Sunshine records from the sink it made the default for the
// connected client, and moving the default to another layout's sink sends the
// game somewhere Sunshine is not recording.
func TestSunshineSelectAudioSinkKeepsSunshinesChoice(t *testing.T) {
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatalf("read sunshine-headless.sh: %v", err)
	}
	text := string(script)
	const begin, end = "# >>> sunshine-audio helpers", "# <<< sunshine-audio helpers"
	i, j := strings.Index(text, begin), strings.Index(text, end)
	fnStart := strings.Index(text, "select_sunshine_audio_sink() {")
	fnEnd := strings.Index(text[fnStart:], "\n}\n")
	if i < 0 || j < i || fnStart < 0 || fnEnd < 0 {
		t.Fatal("sunshine-headless.sh is missing the audio helpers or select_sunshine_audio_sink")
	}
	fn := text[fnStart : fnStart+fnEnd+3]
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	sinks := "263\tsink-sunshine-stereo\tPipeWire\tfloat32le 2ch 48000Hz\tRUNNING\n" +
		"265\tsink-sunshine-surround51\tPipeWire\tfloat32le 6ch 48000Hz\tIDLE\n"
	for _, tc := range []struct {
		name, current, sinks, wantOut, wantSet string
	}{
		{"default already Sunshine's stereo sink", "sink-sunshine-stereo", sinks, "Sunshine audio sink already selected: sink-sunshine-stereo", ""},
		{"default already Sunshine's 5.1 sink", "sink-sunshine-surround51", sinks, "Sunshine audio sink already selected: sink-sunshine-surround51", ""},
		{"default is something else", "auto_null", sinks, "selected Sunshine audio sink: sink-sunshine-stereo", "sink-sunshine-stereo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setFile := filepath.Join(t.TempDir(), "set")
			// pactl stand-in: answers the three calls the helper makes.
			prog := "set -uo pipefail\n" + text[i:j] + "\n" + fn + `
seq() { echo 1; }
sleep() { :; }
as_gamer() {
    shift
    case "$1" in
        get-default-sink) printf '%s\n' "$CURRENT" ;;
        list) printf '%s' "$SINKS" ;;
        set-default-sink) printf '%s' "$2" > "$SET_FILE" ;;
    esac
}
select_sunshine_audio_sink
`
			cmd := exec.Command(bash, "-c", prog)
			cmd.Env = append(os.Environ(), "CURRENT="+tc.current, "SINKS="+tc.sinks, "SET_FILE="+setFile)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("select_sunshine_audio_sink failed: %v\n%s", err, out)
			}
			if strings.TrimSpace(string(out)) != tc.wantOut {
				t.Errorf("output %q, want %q", strings.TrimSpace(string(out)), tc.wantOut)
			}
			set, _ := os.ReadFile(setFile)
			if string(set) != tc.wantSet {
				t.Errorf("set-default-sink got %q, want %q", set, tc.wantSet)
			}
		})
	}
}

func TestSunshineHeadlessSetsHostKeysOnEveryStart(t *testing.T) {
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatalf("read sunshine-headless.sh: %v", err)
	}
	text := string(script)
	helpersEnd := strings.Index(text, "# <<< sunshine-conf helpers")
	if helpersEnd < 0 {
		t.Fatal("sunshine-headless.sh is missing the conf-helper block")
	}
	after := text[helpersEnd:]
	for _, want := range []string{
		"set_sunshine_conf encoder vaapi",
		"set_sunshine_conf capture wlr",
		`set_sunshine_conf adapter_name "$GAMING_RENDER_NODE"`,
		`set_sunshine_conf csrf_allowed_origins "$WEBUI_ORIGINS"`,
		`set_sunshine_conf vaapi_strict_rc_buffer "$(sunshine_switch "${GAMING_VAAPI_STRICT_RC_BUFFER:-}" enabled)"`,
		`set_sunshine_conf upnp "$(sunshine_switch "${GAMING_UPNP:-}" disabled)"`,
	} {
		if !strings.Contains(after, want) {
			t.Fatalf("sunshine-headless.sh does not run %q after defining the helpers", want)
		}
	}
	pipewire := strings.Index(text, "as_gamer_audio pipewire >")
	pulse := strings.Index(text, "as_gamer_audio pipewire-pulse >")
	wireplumber := strings.Index(text, "as_gamer_audio wireplumber >")
	if pipewire < 0 || pulse < pipewire || wireplumber < pulse {
		t.Fatalf("audio stack must start pipewire, pipewire-pulse, wireplumber in that order (offsets %d, %d, %d)", pipewire, pulse, wireplumber)
	}
}

// The rate-control buffer and UPnP settings are written on every start from
// an on/off word. An unset or unreadable value must fall back to the default
// the launch script names (single-frame buffer on, UPnP off), never to
// whatever an earlier conf saved.
func TestSunshineSwitchDefaultsAndOverrides(t *testing.T) {
	for _, tc := range []struct {
		name, strict, upnp, wantStrict, wantUPnP string
	}{
		{name: "unset", wantStrict: "enabled", wantUPnP: "disabled"},
		{name: "operator turns both around", strict: "disabled", upnp: "enabled", wantStrict: "disabled", wantUPnP: "enabled"},
		{name: "other spellings", strict: "OFF", upnp: "True", wantStrict: "disabled", wantUPnP: "enabled"},
		{name: "not an on/off word", strict: "maybe", upnp: "lan", wantStrict: "enabled", wantUPnP: "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := filepath.Join(t.TempDir(), "sunshine.conf")
			saved := "upnp = enabled\nvaapi_strict_rc_buffer = disabled\nstream_audio = enabled\n"
			if err := os.WriteFile(conf, []byte(saved), 0o600); err != nil {
				t.Fatal(err)
			}
			runSunshineConfHelpers(t, conf, `
set_sunshine_conf vaapi_strict_rc_buffer "$(sunshine_switch "${GAMING_VAAPI_STRICT_RC_BUFFER:-}" enabled)"
set_sunshine_conf upnp "$(sunshine_switch "${GAMING_UPNP:-}" disabled)"
`, "GAMING_VAAPI_STRICT_RC_BUFFER="+tc.strict, "GAMING_UPNP="+tc.upnp)
			got, err := os.ReadFile(conf)
			if err != nil {
				t.Fatal(err)
			}
			want := "stream_audio = enabled\nvaapi_strict_rc_buffer = " + tc.wantStrict + "\nupnp = " + tc.wantUPnP + "\n"
			if string(got) != want {
				t.Fatalf("sunshine.conf:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// The audio-sink check must match a sink by its whole name in pactl's list.
// The lookup it replaced read wpctl's status text and took the saved-default
// line ("0. Audio/Sink  <name>") for a sink before Sunshine had created any.
func TestSunshinePulseHasSinkMatchesWholeNames(t *testing.T) {
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatalf("read sunshine-headless.sh: %v", err)
	}
	text := string(script)
	const begin, end = "# >>> sunshine-audio helpers", "# <<< sunshine-audio helpers"
	i, j := strings.Index(text, begin), strings.Index(text, end)
	if i < 0 || j < i {
		t.Fatalf("sunshine-headless.sh is missing the %q ... %q block", begin, end)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	sinks := "52\tauto_null\tPipeWire\tfloat32le 2ch 48000Hz\tSUSPENDED\n" +
		"134\tsink-sunshine-surround51\tPipeWire\tfloat32le 6ch 48000Hz\tRUNNING\n" +
		"104\tsink-sunshine-surround71\tPipeWire\tfloat32le 8ch 48000Hz\tSUSPENDED\n"
	for _, tc := range []struct {
		name, list string
		want       bool
	}{
		{"sink-sunshine-surround51", sinks, true},
		{"sink-sunshine-surround71", sinks, true},
		{"sink-sunshine-stereo", sinks, false},
		// A prefix of a longer name, an index and an empty list are not a match.
		{"sink-sunshine-surround5", sinks, false},
		{"134", sinks, false},
		{"sink-sunshine-surround51", "", false},
	} {
		prog := "set -euo pipefail\n" + text[i:j] + "\nif pulse_has_sink \"$1\"; then echo yes; else echo no; fi\n"
		cmd := exec.Command(bash, "-c", prog, "bash", tc.name)
		cmd.Stdin = strings.NewReader(tc.list)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("pulse_has_sink %q failed: %v\n%s", tc.name, err, out)
		}
		if got := strings.TrimSpace(string(out)) == "yes"; got != tc.want {
			t.Errorf("pulse_has_sink %q = %v, want %v (output %q)", tc.name, got, tc.want, out)
		}
	}
	if strings.Contains(text, "as_gamer wpctl") {
		t.Error("sunshine-headless.sh still selects the sink by a wpctl id")
	}
}

// A restarted container keeps /tmp: the launch script has to clear the last
// session's sockets before it starts anything that waits for a new one, and
// the audio daemons have to start through the helper that raises their
// realtime limit.
func TestSunshineHeadlessClearsStaleSessionSocketsFirst(t *testing.T) {
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatalf("read sunshine-headless.sh: %v", err)
	}
	text := string(script)
	clear := strings.Index(text, `rm -rf "${XDG_RUNTIME_DIR}"/wayland-*`)
	if clear < 0 {
		t.Fatal("sunshine-headless.sh does not clear stale session sockets")
	}
	for _, first := range []string{
		"as_gamer dbus-daemon --session",
		"as_gamer_audio pipewire >",
		`as_gamer sway -c "$SWAY_CONFIG"`,
	} {
		at := strings.Index(text, first)
		if at < 0 {
			t.Fatalf("sunshine-headless.sh no longer runs %q", first)
		}
		if at < clear {
			t.Errorf("%q starts before the stale sockets are cleared", first)
		}
	}
	for _, stale := range []string{`"${XDG_RUNTIME_DIR}"/sway-ipc.*.sock`, `"${XDG_RUNTIME_DIR}"/pipewire-*`, `"${XDG_RUNTIME_DIR}/pulse"`, "/tmp/.X0-lock"} {
		if !strings.Contains(text, stale) {
			t.Errorf("stale-socket cleanup does not cover %s", stale)
		}
	}
	if !strings.Contains(text, `ulimit -r "$GAMING_AUDIO_RTPRIO"`) {
		t.Error("as_gamer_audio does not raise RLIMIT_RTPRIO")
	}
}

// sunshineScriptSection returns the launch script from begin through the
// first end that follows it.
func sunshineScriptSection(t *testing.T, begin, end string) string {
	t.Helper()
	script, err := os.ReadFile("../build/sunshine-headless.sh")
	if err != nil {
		t.Fatalf("read sunshine-headless.sh: %v", err)
	}
	text := string(script)
	i := strings.Index(text, begin)
	if i < 0 {
		t.Fatalf("sunshine-headless.sh is missing %q", begin)
	}
	j := strings.Index(text[i:], end)
	if j < 0 {
		t.Fatalf("sunshine-headless.sh is missing %q after %q", end, begin)
	}
	return text[i : i+j+len(end)]
}

// writeArgRecorder puts a stand-in for a command on dir that appends its
// arguments, one line per call, to the returned file.
func writeArgRecorder(t *testing.T, dir, name string) string {
	t.Helper()
	record := filepath.Join(dir, name+".args")
	stub := "#!/bin/bash\necho \"$*\" >> '" + record + "'\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return record
}

// Quitting the Sunshine app must not shrink the display under a game that is
// still running, unless GAMING_RESOLUTION_ON_QUIT=base asks for the revert.
func TestSunshineResizeHelperOnQuit(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	gen := sunshineScriptSection(t, `GAMING_RES="${GAMING_RESOLUTION:-`, "|| GAMING_RESOLUTION_ON_QUIT=keep\n") +
		sunshineScriptSection(t, `RESIZE_HELPER="${SUNSHINE_STATE_DIR}/sunshine-resize.sh"`, `chmod +x "$RESIZE_HELPER"`) + "\nfi\n"
	const (
		clientMode = "output HEADLESS-1 mode --custom 3840x2160@60Hz"
		baseMode   = "output HEADLESS-1 mode --custom 1920x1080@60Hz"
		keepLog    = "[sunshine-resize] app quit; keeping current mode on HEADLESS-1"
		baseLog    = "[sunshine-resize] set HEADLESS-1 -> 1920x1080@60Hz"
	)
	for _, tc := range []struct {
		name, onQuit, wantLog string
		wantModes             []string
	}{
		{"default keeps the client's mode", "", keepLog, []string{clientMode}},
		{"keep", "keep", keepLog, []string{clientMode}},
		{"an unknown value keeps", `no"pe`, keepLog, []string{clientMode}},
		{"base reverts", "base", baseLog, []string{clientMode, baseMode}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A short path: unix socket names are limited to about 100 bytes.
			dir, err := os.MkdirTemp("", "fx")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			sock, err := net.Listen("unix", filepath.Join(dir, "sway-ipc.0.1.sock"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sock.Close() }()
			record := writeArgRecorder(t, dir, "swaymsg")
			env := append(os.Environ(),
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"SUNSHINE_STATE_DIR="+dir, "XDG_RUNTIME_DIR="+dir,
				"GAMING_RESOLUTION=", "GAMING_FPS=", "GAMING_DYNAMIC_RESOLUTION=",
				"GAMING_RESOLUTION_ON_QUIT="+tc.onQuit,
				"SUNSHINE_CLIENT_WIDTH=3840", "SUNSHINE_CLIENT_HEIGHT=2160", "SUNSHINE_CLIENT_FPS=60")
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.Command(bash, args...)
				cmd.Env = env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%q failed: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			run("-c", "set -euo pipefail\n"+gen)
			helper := filepath.Join(dir, "sunshine-resize.sh")
			run(helper)
			if got := run(helper, "--undo"); got != tc.wantLog {
				t.Errorf("undo logged %q, want %q", got, tc.wantLog)
			}
			raw, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(calls) != len(tc.wantModes) {
				t.Fatalf("swaymsg calls = %q, want modes %q", calls, tc.wantModes)
			}
			for i, want := range tc.wantModes {
				if !strings.HasSuffix(calls[i], want) {
					t.Errorf("swaymsg call %d = %q, want suffix %q", i, calls[i], want)
				}
			}
		})
	}
}

// A fresh sunshine.conf has no global_prep_cmd line. Wiring the resize helper
// must add one instead of ending the script on grep's "no match" exit status.
func TestSunshineResizeHelperWiresIntoAFreshConf(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	gen := sunshineScriptSection(t, `GAMING_RES="${GAMING_RESOLUTION:-`, "|| GAMING_RESOLUTION_ON_QUIT=keep\n") +
		sunshineScriptSection(t, `RESIZE_HELPER="${SUNSHINE_STATE_DIR}/sunshine-resize.sh"`, `--undo\"}]" >> "$SUNSHINE_CONF"`) + "\n    fi\nfi\n"
	dir := t.TempDir()
	conf := filepath.Join(dir, "sunshine.conf")
	if err := os.WriteFile(conf, []byte("origin_web_ui_allowed = lan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "-c", "set -euo pipefail\n"+gen)
	cmd.Env = append(os.Environ(), "SUNSHINE_STATE_DIR="+dir, "SUNSHINE_CONF="+conf,
		"GAMING_RESOLUTION=", "GAMING_FPS=", "GAMING_DYNAMIC_RESOLUTION=", "GAMING_RESOLUTION_ON_QUIT=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wiring the helper into a fresh conf failed: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(dir, "sunshine-resize.sh")
	want := `global_prep_cmd = [{"do":"` + helper + `","undo":"` + helper + ` --undo"}]`
	if got := string(raw); !strings.Contains(got, want) || !strings.Contains(got, "origin_web_ui_allowed = lan") {
		t.Errorf("sunshine.conf = %q, want the kept line and %q", got, want)
	}
}

// Sunshine's own thread-priority requests need RLIMIT_NICE raised before it
// starts. The limit must be set in Sunshine's subshell only, 0 must leave the
// default alone, and a refused raise must not stop Sunshine from starting.
// ulimit is a stand-in here: RLIMIT_NICE exists on Linux only.
func TestSunshineStartRaisesNiceLimit(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	start := sunshineScriptSection(t, `GAMING_SUNSHINE_NICE_LIMIT="${GAMING_SUNSHINE_NICE_LIMIT:-`, "\n) &\n")
	for _, tc := range []struct {
		name, limit string
		refuse      bool
		want        string
	}{
		{"default", "", false, "ulimit -e 35\nsunshine started"},
		{"a chosen limit", "30", false, "ulimit -e 30\nsunshine started"},
		{"0 keeps the default limit", "0", false, "sunshine started"},
		{"not a number keeps the default limit", "high", false, "sunshine started"},
		{"a refused raise still starts", "", true,
			"ulimit -e 35\nwarning: could not raise RLIMIT_NICE; Sunshine's threads run at ordinary priority\nsunshine started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stub := "#!/bin/bash\necho 'sunshine started'\n"
			if err := os.WriteFile(filepath.Join(dir, "sunshine"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			rc := "0"
			if tc.refuse {
				rc = "1"
			}
			script := "set -euo pipefail\nulimit() { LIMIT_SET=1; echo \"ulimit $*\"; return " + rc + "; }\n" + start +
				"wait $!\n[ -z \"${LIMIT_SET:-}\" ] || echo 'the limit was set in the script shell'\n"
			cmd := exec.Command(bash, "-c", script)
			cmd.Env = append(os.Environ(),
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"XDG_RUNTIME_DIR="+dir, "SUNSHINE_HOME="+dir, "SUNSHINE_CONFIG_HOME="+dir,
				"SUNSHINE_DATA_HOME="+dir, "SUNSHINE_CONF="+filepath.Join(dir, "sunshine.conf"),
				"GAMING_SUNSHINE_NICE_LIMIT="+tc.limit)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("start section failed: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != tc.want {
				t.Errorf("start section printed %q, want %q", got, tc.want)
			}
		})
	}
}

// Steam started from the Sunshine app list needs the session's explicit group
// list: --init-groups drops the host device gids, and with them the access to
// Sunshine's virtual gamepads.
func TestSunshineSteamAppKeepsSessionGroups(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	record := writeArgRecorder(t, dir, "setpriv")
	gen := "set -euo pipefail\nGAMER_ENV=(HOME=/home/x USER=gamer)\n" +
		sunshineScriptSection(t, `STEAM_APP_SH="${SUNSHINE_STATE_DIR}/steam-app.sh"`, `chmod +x "$STEAM_APP_SH"`) + "\nfi\n"
	env := append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SUNSHINE_STATE_DIR="+dir, "STEAM_BIN=/usr/games/steam",
		"GAMING_USER=gamer", "GAMING_UID=1000", "GAMING_GID=1001",
		"SESSION_SUPPLEMENTARY_GIDS=1001,44,992")
	wrapper := filepath.Join(dir, "steam-app.sh")
	for _, args := range [][]string{{"-c", gen}, {wrapper}} {
		cmd := exec.Command(bash, args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%q failed: %v\n%s", args, err, out)
		}
	}
	text, err := os.ReadFile(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(text), "--init-groups") {
		t.Errorf("steam-app.sh still uses --init-groups:\n%s", text)
	}
	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	want := "--reuid 1000 --regid 1001 --groups 1001,44,992 env HOME=/home/x USER=gamer DISPLAY=:0 /usr/games/steam steam://open/bigpicture"
	if strings.TrimSpace(string(got)) != want {
		t.Errorf("setpriv args = %q, want %q", strings.TrimSpace(string(got)), want)
	}
}

// runRetroSection runs the launch script's Retro app section (helpers through
// the closing fi) against a state dir, with a stand-in for setpriv on PATH.
func runRetroSection(t *testing.T, state string, env ...string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not available")
	}
	prog := "set -euo pipefail\nGAMER_ENV=(HOME=/home/x USER=gamer)\n" +
		"GAMING_UID=$(id -u); GAMING_GID=$(id -g)\nSUNSHINE_APPS=\"${SUNSHINE_STATE_DIR}/apps.json\"\n" +
		sunshineScriptSection(t, "# >>> sunshine-apps helpers", `echo "retro frontend: ${RETRO_CMD} (library ${GAMING_EMULATION_DIR})"`) + "\nfi\n"
	cmd := exec.Command(bash, "-c", prog)
	cmd.Env = append(append(os.Environ(),
		"SUNSHINE_STATE_DIR="+filepath.Join(state, "sunshine"), "GAMING_STATE_DIR="+state,
		"GAMER_HOME="+filepath.Join(state, "home"), "SESSION_SUPPLEMENTARY_GIDS=1001,44,992"), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("retro section failed: %v\n%s", err, out)
	}
	return string(out)
}

// appNames returns the app names in an apps.json, in file order.
func appNames(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Apps []struct {
			Name string `json:"name"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("apps.json does not parse: %v\n%s", err, raw)
	}
	names := make([]string, 0, len(doc.Apps))
	for _, a := range doc.Apps {
		names = append(names, a.Name)
	}
	return names
}

// The Retro app joins an apps.json the owner may have edited: it is appended
// by name, the owner's entries keep their place, a second start adds nothing,
// and the wrapper re-enters the session with the session's own groups.
func TestSunshineRetroAppMergesIntoExistingApps(t *testing.T) {
	state := t.TempDir()
	sun := filepath.Join(state, "sunshine")
	if err := os.MkdirAll(sun, 0o755); err != nil {
		t.Fatal(err)
	}
	apps := filepath.Join(sun, "apps.json")
	const owned = `{ "env": {}, "apps": [ { "name": "Desktop", "image-path": "desktop" }, { "name": "My Game", "cmd": "mygame --fullscreen" }, { "name": "Steam Big Picture", "detached": ["/x/steam-app.sh"] } ] }`
	if err := os.WriteFile(apps, []byte(owned), 0o644); err != nil {
		t.Fatal(err)
	}
	out := runRetroSection(t, state, "GAMING_RETRO_CMD=/opt/emulation/es-de/AppRun --no-splash")
	if !strings.Contains(out, "added Sunshine app: Retro") {
		t.Errorf("first start did not report adding the app:\n%s", out)
	}
	want := []string{"Desktop", "My Game", "Steam Big Picture", "Retro"}
	if got := appNames(t, apps); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("apps = %v, want %v", got, want)
	}
	first, _ := os.ReadFile(apps)
	if !strings.Contains(string(first), `"mygame --fullscreen"`) {
		t.Errorf("the owner's entry was changed:\n%s", first)
	}
	wrapper, err := os.ReadFile(filepath.Join(sun, "retro-app.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		"--groups 1001,44,992", "HOME=/home/x USER=gamer DISPLAY=:0",
		"FLEXINFER_EMULATION_DIR=" + filepath.Join(state, "emulation"),
		"/opt/emulation/es-de/AppRun --no-splash",
	} {
		if !strings.Contains(string(wrapper), part) {
			t.Errorf("retro-app.sh is missing %q:\n%s", part, wrapper)
		}
	}
	if strings.Contains(string(wrapper), "--init-groups") {
		t.Errorf("retro-app.sh uses --init-groups:\n%s", wrapper)
	}
	for _, sub := range []string{"roms", "bios", "saves", "states"} {
		if info, err := os.Stat(filepath.Join(state, "emulation", sub)); err != nil || !info.IsDir() {
			t.Errorf("library folder %s was not created", sub)
		}
	}
	if out := runRetroSection(t, state, "GAMING_RETRO_CMD=/opt/emulation/es-de/AppRun --no-splash"); strings.Contains(out, "added Sunshine app") {
		t.Errorf("second start added the app again:\n%s", out)
	}
	if second, _ := os.ReadFile(apps); string(second) != string(first) {
		t.Errorf("second start rewrote apps.json:\n%s", second)
	}
}

// With no frontend on the host, or with GAMING_RETRO=off, the section leaves
// the state dir exactly as it found it.
func TestSunshineRetroAppIsInertWithoutAFrontend(t *testing.T) {
	const owned = `{ "env": {}, "apps": [ { "name": "Desktop" } ] }`
	for _, env := range [][]string{
		{"PATH=/usr/bin:/bin"}, // no flatpak, no /opt/emulation, empty library
		{"GAMING_RETRO=off", "GAMING_RETRO_CMD=/opt/emulation/es-de/AppRun"},
		{"GAMING_RETRO=OFF", "GAMING_RETRO_CMD=/opt/emulation/es-de/AppRun"},
	} {
		state := t.TempDir()
		sun := filepath.Join(state, "sunshine")
		if err := os.MkdirAll(sun, 0o755); err != nil {
			t.Fatal(err)
		}
		apps := filepath.Join(sun, "apps.json")
		if err := os.WriteFile(apps, []byte(owned), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat("/opt/emulation/es-de/AppRun"); err == nil {
			t.Skip("this machine has a baked ES-DE")
		}
		out := runRetroSection(t, state, env...)
		if got, _ := os.ReadFile(apps); string(got) != owned {
			t.Errorf("%v: apps.json changed:\n%s", env, got)
		}
		for _, p := range []string{filepath.Join(sun, "retro-app.sh"), filepath.Join(state, "emulation")} {
			if _, err := os.Stat(p); err == nil {
				t.Errorf("%v: %s was created", env, p)
			}
		}
		if strings.Contains(out, "retro frontend:") {
			t.Errorf("%v: a frontend was reported:\n%s", env, out)
		}
	}
}

// An ES-DE AppImage dropped into the library is found only when it can run,
// and is started extracted because the container has no FUSE device. An
// apps.json that does not parse is never rewritten.
func TestSunshineRetroFrontendSearchAndBrokenApps(t *testing.T) {
	state := t.TempDir()
	sun, lib := filepath.Join(state, "sunshine"), filepath.Join(state, "emulation")
	for _, d := range []string{sun, lib} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	apps := filepath.Join(sun, "apps.json")
	const broken = `{ "apps": [ { "name": "Desktop" }, `
	if err := os.WriteFile(apps, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(lib, "ES-DE_x64.AppImage")
	if err := os.WriteFile(image, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := runRetroSection(t, state, "PATH=/usr/bin:/bin"); strings.Contains(out, "retro frontend:") {
		t.Errorf("an AppImage without the execute bit was used:\n%s", out)
	}
	if err := os.Chmod(image, 0o755); err != nil {
		t.Fatal(err)
	}
	out := runRetroSection(t, state, "PATH=/usr/bin:/bin")
	if !strings.Contains(out, "retro frontend: env APPIMAGE_EXTRACT_AND_RUN=1 "+image) {
		t.Errorf("the library AppImage was not picked up:\n%s", out)
	}
	if !strings.Contains(out, "app 'Retro' not added") {
		t.Errorf("no warning for the unreadable apps.json:\n%s", out)
	}
	if got, _ := os.ReadFile(apps); string(got) != broken {
		t.Errorf("a broken apps.json was rewritten:\n%s", got)
	}
}
