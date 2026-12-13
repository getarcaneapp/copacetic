package imageloader

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"getarcane.dev/copacetic/internal/buildkit/connhelpers"
	dockerClient "github.com/moby/moby/client"
	log "github.com/sirupsen/logrus"
	kitdocker "kit.getarcane.app/docker"
)

// dockerAPIClient defines the interface for Docker client operations needed by dockerLoader.
// This allows for easier mocking in tests.
type dockerAPIClient interface {
	Ping(ctx context.Context, options dockerClient.PingOptions) (dockerClient.PingResult, error)
	ImageLoad(ctx context.Context, input io.Reader, loadOpts ...dockerClient.ImageLoadOption) (dockerClient.ImageLoadResult, error)
}

type dockerLoader struct{ cli dockerAPIClient }

func probeDocker(ctx context.Context) (Loader, bool) {
	opts := []dockerClient.Opt{
		dockerClient.FromEnv,
	}

	// If DOCKER_HOST is not set, try to resolve from docker context
	if os.Getenv(dockerClient.EnvOverrideHost) == "" {
		addr, err := connhelpers.AddrFromDockerContext()
		if err != nil {
			log.WithError(err).Error("Error loading docker context, falling back to env")
		} else if addr != "" {
			opts = append(opts, dockerClient.WithHost(addr))
		}
	}

	cli, err := dockerClient.New(opts...)
	if err != nil {
		return nil, false
	}
	if _, err = cli.Ping(ctx, dockerClient.PingOptions{}); err != nil {
		return nil, false
	}
	return &dockerLoader{cli: cli}, true
}

// Load streams the tarball into either Docker or Podman.
func (d *dockerLoader) Load(ctx context.Context, tar io.Reader, _ string) error {
	log.Debug("Loading image stream using Docker API client")
	resp, err := d.cli.ImageLoad(ctx, tar, dockerClient.ImageLoadWithQuiet(false))
	if err != nil {
		return fmt.Errorf("docker ImageLoad: %w", err)
	}
	defer resp.Close()

	var buf bytes.Buffer
	if err := kitdocker.RenderJSONMessageStream(io.TeeReader(resp, &buf), io.Discard); err != nil {
		return fmt.Errorf("ImageLoad error: %w", err)
	}

	// RenderJSONMessageStream checks errorDetail; also surface legacy top-level "error" fields.
	scanner := bufio.NewScanner(&buf)
	for scanner.Scan() {
		var jsonResp struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &jsonResp); err == nil && jsonResp.Error != "" {
			return fmt.Errorf("ImageLoad error: %s", jsonResp.Error)
		}
	}

	log.Debug("image loaded successfully via Docker API")
	return nil
}
