package main

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
)

var (
	probeWindowsTelemetry = verifyWindowsTelemetry
	inspectLaneTask       = laneservice.WindowsTaskStatus
	startLaneTask         = startWindowsLane
	stopLaneTask          = stopWindowsLane
	captureLaneTask       = captureWindowsLane
)

// A valid, empty OTLP export proves the receiver speaks the protocol before
// Codex is routed to it. The request contains no records to ingest.
func verifyWindowsTelemetry(addr string) error {
	config := telemetry.Config{Addr: addr}
	if err := config.Validate(); err != nil {
		return err
	}
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// An empty protobuf message encodes an ExportLogsServiceRequest with zero records.
	resp, err := client.Post("http://"+config.Addr+"/v1/logs", "application/x-protobuf", http.NoBody)
	if err != nil {
		return fmt.Errorf("Windows telemetry readiness: %w", err)
	}
	defer resp.Body.Close()
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	reply := plogotlp.NewExportResponse()
	if err != nil || len(body) > 4096 || resp.StatusCode != http.StatusOK || media != "application/x-protobuf" || reply.UnmarshalProto(body) != nil || reply.PartialSuccess().RejectedLogRecords() != 0 {
		return fmt.Errorf("Windows telemetry at %s did not acknowledge an empty OTLP export (HTTP %d)", addr, resp.StatusCode)
	}
	return nil
}
