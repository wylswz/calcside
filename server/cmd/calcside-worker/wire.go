//go:build wireinject

package main

import (
	"context"

	"github.com/google/wire"

	"calcside/cmd/calcside-worker/internal/config"
)

func initializeWorker(ctx context.Context, cfg config.WorkerConfig) (*workerApp, func(), error) {
	wire.Build(provideSecretSource, provideWorkerSharedKey, provideNodeID, provideExtCache, provideNodeConfig, provideRuntime, provideServingAgent, provideServer, wire.Struct(new(workerApp), "*"))
	return nil, nil, nil
}
