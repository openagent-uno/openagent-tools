package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestServeBrokerWaitsForMaintenanceOnShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := make(chan time.Duration, 1)
	stopping := make(chan struct{})
	release := make(chan struct{}, 1)
	defer close(release)
	done := make(chan error, 1)
	go func() {
		done <- serveBroker(ctx, &http.Server{Addr: "127.0.0.1:0"}, func(ctx context.Context, interval time.Duration) error {
			started <- interval
			<-ctx.Done()
			close(stopping)
			<-release
			return nil
		})
	}()

	select {
	case interval := <-started:
		if interval != time.Minute {
			t.Fatalf("unexpected maintenance interval: %s", interval)
		}
	case <-ctx.Done():
		t.Fatal("maintenance did not start")
	}
	cancel()
	select {
	case <-stopping:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown did not cancel maintenance")
	}
	select {
	case <-done:
		t.Fatal("broker returned while maintenance still owned the vault")
	case <-time.After(20 * time.Millisecond):
	}
	release <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("broker shutdown failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("broker did not stop after maintenance returned")
	}
}

func TestServeBrokerStopsOnMaintenanceFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	server := &http.Server{Addr: "127.0.0.1:0"}
	err := serveBroker(ctx, server, func(context.Context, time.Duration) error {
		return errors.New("private fixture vault error")
	})
	if err != errCentralMaintenance || ctx.Err() != nil {
		t.Fatalf("maintenance did not stop the listener with a sanitized error: %v", err)
	}
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("listener remained open after maintenance failed: %v", err)
	}
}

func TestServeBrokerCancelsMaintenanceOnListenFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	exited := make(chan struct{})
	err := serveBroker(ctx, &http.Server{Addr: "invalid::address"}, func(ctx context.Context, _ time.Duration) error {
		<-ctx.Done()
		close(exited)
		return nil
	})
	if err != errStartup || ctx.Err() != nil {
		t.Fatalf("listener failure did not stop the service: %v", err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("maintenance still owned the vault after listener failure")
	}
}
