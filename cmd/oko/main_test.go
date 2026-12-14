package main

import (
	"testing"
	"time"

	"github.com/spy4x/oko/internal/config"
)

func TestWriteTimeoutFollowsUptimeTimeout(t *testing.T) {
	tests := []struct {
		uptime time.Duration
		want   time.Duration
	}{
		{5 * time.Second, 15 * time.Second},
		{7 * time.Second, 15 * time.Second},
		{30 * time.Second, 60 * time.Second},
		{2 * time.Minute, 4 * time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.uptime.String(), func(t *testing.T) {
			got := writeTimeout(config.Config{UptimeTimeout: tc.uptime})
			if got != tc.want {
				t.Fatalf("writeTimeout(%v) = %v, want %v", tc.uptime, got, tc.want)
			}
		})
	}
}
