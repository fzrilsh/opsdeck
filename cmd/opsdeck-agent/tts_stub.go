//go:build !darwin

package main

import (
	"context"
	"errors"
)

type localTTSEngine struct{}

func newLocalTTSEngine(_, _, _ string, _ int) *localTTSEngine {
	return &localTTSEngine{}
}

func (e *localTTSEngine) Status() (bool, int) {
	return false, 0
}

func (e *localTTSEngine) StartAsync(_ context.Context, _ func(sampleRate int)) {}

func (e *localTTSEngine) Shutdown() {}

func (e *localTTSEngine) Cancel(_ string) {}

func (e *localTTSEngine) Synthesize(
	_ context.Context,
	_ string,
	_ int,
	_ string,
	_ bool,
	_ func(flags uint16, pcm []byte) error,
) error {
	return errors.New("local TTS is only supported on macOS (darwin)")
}
