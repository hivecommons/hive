package hivectl

import (
	"context"
	"net/http"
	"time"
)

// Stub: compiles and reports nothing. The feature's own commit replaces this file.

type RelayImagePullV1 struct {
	Image     string                    `json:"image" yaml:"image"`
	StartedAt string                    `json:"started_at" yaml:"started_at"`
	Progress  *RelayImagePullProgressV1 `json:"progress,omitempty" yaml:"progress,omitempty"`
}

type RelayImagePullProgressV1 struct {
	LayersTotal int   `json:"layers_total" yaml:"layers_total"`
	LayersDone  int   `json:"layers_done" yaml:"layers_done"`
	BytesTotal  int64 `json:"bytes_total" yaml:"bytes_total"`
	BytesDone   int64 `json:"bytes_done" yaml:"bytes_done"`
}

var (
	relayImagePullInterval = time.Second
	relayImageLayers       = fetchRelayImageLayers
	relayRegistryClient    = &http.Client{Timeout: 10 * time.Second}
)

func fetchRelayImageLayers(context.Context, string) map[string]int64 { return nil }
