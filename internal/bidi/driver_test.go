package bidi

import (
	"context"
	"errors"
	"testing"
)

func TestConnectWithSpentDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d, err := Connect(ctx, "ws://127.0.0.1:1/session")
	if d != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect = %v, %v; want the error of the context", d, err)
	}
}
