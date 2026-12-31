package backend

import (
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
