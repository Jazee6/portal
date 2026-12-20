// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package gcc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// runUsages feeds usages to a rate controller that starts at target and returns the target after each
// update (the first usage only initializes the controller).
func runUsages(target, received, sent int, usages ...usage) []int {
	var out []int
	c := newRateController(time.Now, target, 10_000, 50_000_000, func(ds DelayStats) {
		out = append(out, ds.TargetBitrate)
	})
	c.onReceivedRate(received)
	if sent > 0 {
		c.onSentRate(sent)
	}
	c.updateRTT(10 * time.Millisecond)
	for _, u := range usages {
		c.onDelayStats(DelayStats{Usage: u})
	}

	return out
}

// Sending at the target (not app-limited), overuse still drops the target to beta times the received rate.
func TestRateControllerDecreaseWhenSending(t *testing.T) {
	assert.Equal(t, []int{850_000}, runUsages(8_000_000, 1_000_000, 8_000_000, usageNormal, usageOver))
	// Unknown send rate: unchanged behaviour.
	assert.Equal(t, []int{850_000}, runUsages(8_000_000, 1_000_000, 0, usageNormal, usageOver))
}

// An idle sender (a static screen sends 40-80 kbps) must not have its target collapse to beta times what it
// chose to send: back off from the target instead.
func TestRateControllerAppLimitedDecrease(t *testing.T) {
	assert.Equal(t, []int{6_800_000}, runUsages(8_000_000, 80_000, 80_000, usageNormal, usageOver))
}

// An idle sender learns nothing about spare capacity: the target holds instead of growing 8% a second.
func TestRateControllerAppLimitedHold(t *testing.T) {
	assert.Equal(t, []int{8_000_000, 8_000_000, 8_000_000},
		runUsages(8_000_000, 80_000, 80_000, usageNormal, usageNormal, usageNormal, usageNormal))
}

func TestRateControllerRun(t *testing.T) {
	cases := []struct {
		name           string
		initialBitrate int
		usage          []usage
		expected       []DelayStats
	}{
		{
			name:           "empty",
			initialBitrate: 100_000,
			usage:          []usage{},
			expected:       []DelayStats{},
		},
		{
			name:           "increasesMultiplicativelyBy8000",
			initialBitrate: 100_000,
			usage:          []usage{usageNormal, usageNormal},
			expected: []DelayStats{{
				Usage:         usageNormal,
				State:         stateIncrease,
				TargetBitrate: 108_000,
				Estimate:      0,
				Threshold:     0,
			}},
		},
	}

	t0 := time.Time{}
	mockNoFn := func() time.Time {
		t0 = t0.Add(100 * time.Millisecond)

		return t0
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := make(chan DelayStats)
			dc := newRateController(mockNoFn, 100_000, 1_000, 50_000_000, func(ds DelayStats) {
				out <- ds
			})
			in := make(chan DelayStats)
			dc.onReceivedRate(100_000)
			dc.updateRTT(300 * time.Millisecond)
			go func() {
				defer close(out)
				for _, state := range tc.usage {
					dc.onDelayStats(DelayStats{
						Measurement:   0,
						Estimate:      0,
						Threshold:     0,
						Usage:         state,
						State:         0,
						TargetBitrate: 0,
					})
				}
				close(in)
			}()
			received := []DelayStats{}
			for ds := range out {
				received = append(received, ds)
			}
			if len(tc.expected) > 0 {
				assert.Equal(t, tc.expected[0], received[0])
			}
		})
	}
}
