package main

import (
	"context"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// mysqlPoolWorker logs the serve process's MySQL pool limits and waits (hk
// 9696). On PostgreSQL it ends at once.
type mysqlPoolWorker struct{ store *store.Store }

func (w mysqlPoolWorker) Run(ctx context.Context) { w.store.LogMySQLPool(ctx) }
