package main

import (
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentFlags_Defaults(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	interval := fs.Duration("interval", 30*time.Second, "")
	metricsPort := fs.Int("metrics-port", 9100, "")
	labelPrefix := fs.String("label-prefix", "flexinfer.ai/", "")

	err := fs.Parse([]string{})
	assert.NoError(t, err)
	assert.Equal(t, 30*time.Second, *interval)
	assert.Equal(t, 9100, *metricsPort)
	assert.Equal(t, "flexinfer.ai/", *labelPrefix)
}

// TestAgentDockerfile_AptIndexBustsUpgradeCache guards the agent image against
// a reused `apt-get upgrade` layer: the upgrade RUN must bind-mount a scratch
// stage that ADDs the bookworm-security package index, so the step's cache key
// changes whenever Debian publishes security packages.
func TestAgentDockerfile_AptIndexBustsUpgradeCache(t *testing.T) {
	data, err := os.ReadFile("../../build/Dockerfile.agent.bin")
	require.NoError(t, err)

	// Join continuation lines so each instruction is a single line.
	joined := strings.ReplaceAll(string(data), "\\\n", " ")

	fromRe := regexp.MustCompile(`(?i)^FROM\s+scratch\s+AS\s+(\S+)`)
	var stage, indexStage, upgradeRun string
	for _, line := range strings.Split(joined, "\n") {
		line = strings.TrimSpace(line)
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "FROM "):
			stage = ""
			if m := fromRe.FindStringSubmatch(line); m != nil {
				stage = m[1]
			}
		case strings.HasPrefix(upper, "ADD ") && stage != "" &&
			strings.Contains(line, "https://deb.debian.org/debian-security/dists/bookworm-security/"):
			indexStage = stage
		case strings.HasPrefix(upper, "RUN ") && strings.Contains(line, "apt-get upgrade"):
			upgradeRun = line
		}
	}

	require.NotEmpty(t, indexStage, "no FROM scratch stage ADDs the bookworm-security package index")
	require.NotEmpty(t, upgradeRun, "no RUN instruction runs apt-get upgrade")
	assert.Contains(t, upgradeRun, "--mount=type=bind,from="+indexStage,
		"apt-get upgrade RUN must bind-mount the %s stage", indexStage)
}

func TestAgentFlags_CustomInterval(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	interval := fs.Duration("interval", 30*time.Second, "")

	err := fs.Parse([]string{"-interval", "1m"})
	assert.NoError(t, err)
	assert.Equal(t, 1*time.Minute, *interval)
}

func TestAgentFlags_CustomLabelPrefix(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	labelPrefix := fs.String("label-prefix", "flexinfer.ai/", "")

	err := fs.Parse([]string{"-label-prefix", "custom.io/"})
	assert.NoError(t, err)
	assert.Equal(t, "custom.io/", *labelPrefix)
}
