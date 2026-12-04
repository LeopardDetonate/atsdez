// free signals: https://194-242-56-10.sslip.io/m/gh
//go:build !linux

package observatory

import (
	"context"
	"errors"
)

type TelemetryReceiver struct{}

func (h *Hub) ListenTelemetry(string) (*TelemetryReceiver, error) {
	return nil, errors.New("node telemetry requires Linux Unix credentials")
}
func (r *TelemetryReceiver) Close()                        {}
func (r *TelemetryReceiver) Run(ctx context.Context) error { return ctx.Err() }
