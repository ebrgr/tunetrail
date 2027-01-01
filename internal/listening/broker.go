package listening

import (
	"fmt"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/google/uuid"
)

// Fixed ceilings for open live streams (ISSUE-084). The total one exists because
// one person can use many addresses. Callers name the client with httpx.ClientKey (#115).
const (
	MaxStreamsPerClient = 8
	MaxStreams          = 64
)

// Network displays have their own ceilings, so devices and browsers can never
// take each other's slots (ISSUE-392).
const (
	MaxDeviceStreamsPerClient = 4
	MaxDeviceStreams          = 16
)

// streamBudget counts the open streams of one kind of client (ISSUE-392).
type streamBudget struct {
	clients                     map[string]int
	total, maxTotal, maxClients int
}

// broker only carries "something changed" signals, never track data, so a
// subscriber reads the state again under its own profile.
var broker = struct {
	sync.Mutex
	profiles          map[int32]map[chan struct{}]struct{}
	browsers, devices streamBudget
}{
	profiles: map[int32]map[chan struct{}]struct{}{},
	browsers: streamBudget{clients: map[string]int{}, maxTotal: MaxStreams, maxClients: MaxStreamsPerClient},
	devices:  streamBudget{clients: map[string]int{}, maxTotal: MaxDeviceStreams, maxClients: MaxDeviceStreamsPerClient},
}

// Subscribe reserves a stream slot and returns the profile's change signal. The
// release function frees the slot and is safe to call more than once.
func Subscribe(profile int32, client string) (<-chan struct{}, func(), bool) {
	return subscribe(&broker.browsers, profile, client)
}

// SubscribeDevice is Subscribe under the network display ceilings (ISSUE-392).
func SubscribeDevice(profile int32, client string) (<-chan struct{}, func(), bool) {
	return subscribe(&broker.devices, profile, client)
}

// subscribe registers one stream and charges it to the given budget (ISSUE-392).
func subscribe(budget *streamBudget, profile int32, client string) (<-chan struct{}, func(), bool) {
	broker.Lock()
	defer broker.Unlock()
	if budget.total >= budget.maxTotal || budget.clients[client] >= budget.maxClients {
		return nil, nil, false
	}
	// One buffered slot coalesces bursts and keeps Notify from ever blocking.
	signal := make(chan struct{}, 1)
	if broker.profiles[profile] == nil {
		broker.profiles[profile] = map[chan struct{}]struct{}{}
	}
	broker.profiles[profile][signal] = struct{}{}
	budget.clients[client]++
	budget.total++
	var once sync.Once
	return signal, func() {
		once.Do(func() {
			broker.Lock()
			defer broker.Unlock()
			delete(broker.profiles[profile], signal)
			if len(broker.profiles[profile]) == 0 {
				delete(broker.profiles, profile)
			}
			if budget.clients[client]--; budget.clients[client] == 0 {
				delete(budget.clients, client)
			}
			budget.total--
		})
	}, true
}

// Notify wakes the streams of one profile after its playback state changed.
func Notify(profile int32) {
	broker.Lock()
	defer broker.Unlock()
	for signal := range broker.profiles[profile] {
		select {
		case signal <- struct{}{}:
		default:
		}
	}
}

// State identifies the profile's current playback without touching the database.
// The opaque cache revision changes on every submission, including same-track updates.
// The expiry is zero when nothing is playing.
func State(profile int32) (string, time.Time) {
	value, version, expiresAt, ok := memkv.Store.GetExpiringVersioned(fmt.Sprintf("now-playing:%d", profile))
	_, valid := value.(NowPlayingEntry)
	if !ok || !valid {
		return "none", time.Time{}
	}
	return playbackToken(version), expiresAt
}

// A process identity prevents a restarted cache counter from matching an open browser tab.
var playbackGeneration = uuid.NewString()

// playbackToken exposes only a process identity and revision, never submitted metadata.
func playbackToken(version uint64) string {
	return fmt.Sprintf("v%s.%d", playbackGeneration, version)
}
