package webui

import (
	"context"
	"runtime/debug"
	"sync"
	"time"

	"github.com/ebrgr/tunetrail/internal/logger"
)

// homeReaders is how many goroutines read the sections of a Home that is loading alone (#108): the
// one of the request and its helpers. When several Homes load at once, each one is read in sequence,
// because more readers would delay the listens being saved.
const homeReaders = 3

// homeHelperDelay keeps the helpers out of a Home that is already fast, from the caches or from a
// small history. There they would spend CPU time, mostly on opening database connections, for a gain
// of a few milliseconds.
const homeHelperDelay = 25 * time.Millisecond

// homeSection is one independent part of Home. load fills a private copy of the page, and keep
// moves its fields to the real page once every section has finished.
type homeSection struct {
	load func(own *LivePage, fail homeFail)
	keep func(own *LivePage)

	own      LivePage
	failures []homeFailure
}

// homeFail records a failed read and reports whether err is one.
type homeFail func(key string, err error) bool

type homeFailure struct {
	key string
	err error
}

// failHome marks one section of the page as unavailable and logs the reason.
func failHome(ctx context.Context, p *LivePage, key string, err error) {
	p.Errors[key] = true
	logger.FromContext(ctx).Err(err).Msgf("HTML home %s failed", key)
}

// loadHomeSections runs the sections together and then assembles them in their order, so fields,
// errors and logs do not depend on which one finished first. Nothing writes to p meanwhile.
func (h *Pages) loadHomeSections(ctx context.Context, p *LivePage, sections []*homeSection) {
	h.runHome(ctx, len(sections), func(i int) {
		s := sections[i]
		s.own = *p
		s.own.Errors = map[string]bool{}
		s.load(&s.own, func(key string, err error) bool {
			if err == nil {
				return false
			}
			s.own.Errors[key] = true
			s.failures = append(s.failures, homeFailure{key, err})
			return true
		})
	})
	for _, s := range sections {
		s.keep(&s.own)
		for key := range s.own.Errors {
			p.Errors[key] = true
		}
		for _, f := range s.failures {
			failHome(ctx, p, f.key, f.err)
		}
	}
}

// runHome calls run for each index from 0 to n-1 on this goroutine and, after homeHelperDelay, on
// helpers while no other Home is loading. It returns after all of them have stopped. Every read receives
// the request context, so a cancelled request ends the current reads and the later ones fail at once,
// as they did in sequence. A panic is raised again here, where the server already recovers from the
// panics of a request.
func (h *Pages) runHome(ctx context.Context, n int, run func(i int)) {
	h.homesLoading.Add(1)
	defer h.homesLoading.Add(-1)
	var (
		mu       sync.Mutex
		next     int
		panicked bool
		reason   any
	)
	take := func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		if panicked || next == n {
			return 0, false
		}
		next++
		return next - 1, true
	}
	work := func(stay func() bool) {
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			// Raising it again loses the stack of the section, so it is logged here.
			logger.FromContext(ctx).Error().Bytes("section_stack", debug.Stack()).Msg("HTML home section panicked")
			mu.Lock()
			defer mu.Unlock()
			if !panicked {
				panicked, reason = true, r
			}
		}()
		for stay() {
			i, ok := take()
			if !ok {
				return
			}
			run(i)
		}
	}
	var helpers sync.WaitGroup
	done := make(chan struct{})
	for range min(homeReaders, n) - 1 {
		helpers.Go(func() {
			select {
			case <-time.After(homeHelperDelay):
				// A helper leaves between two sections when another Home arrives.
				work(func() bool { return h.homesLoading.Load() == 1 })
			case <-done:
			}
		})
	}
	work(func() bool { return true })
	close(done)
	helpers.Wait()
	if panicked {
		panic(reason)
	}
}
