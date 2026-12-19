package engine

import (
	"fmt"
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
)

// HealthCheck asks the running server for its health on the configured address
// (ISSUE-320). The container image runs it as `tunetrail healthcheck`.
func HealthCheck(getenv func(string) string) error {
	addr, err := cfg.ProbeAddr(getenv)
	if err != nil {
		return fmt.Errorf("HealthCheck: %w", err)
	}
	// The TuneTrail probe stays below the image's 5s timeout and never uses
	// a proxy from the environment.
	client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil}}
	response, err := client.Get("http://" + addr + "/apis/tunetrail/v1/health")
	if err != nil {
		return fmt.Errorf("HealthCheck: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HealthCheck: unexpected status %d", response.StatusCode)
	}
	return nil
}
