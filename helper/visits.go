package main

import (
	"context"
	"sync"
	"time"
)

// visits keeps count of the connections the TV takes the stream over.
type visits struct {
	ended context.Context // cancelled when the show is over
	end   context.CancelFunc

	lock      sync.Mutex
	active    map[*visit]bool
	joins     int // how many times the TV opened the stream
	idleSince time.Time
}

type visit struct {
	ctx    context.Context // cancelled when it is time to close the connection
	cancel context.CancelFunc
}

func newVisits() *visits {
	v := &visits{active: map[*visit]bool{}, idleSince: time.Now()}
	v.ended, v.end = context.WithCancel(context.Background())
	return v
}

func (v *visits) over() bool { return v.ended.Err() != nil }

func (v *visits) enter() *visit {
	v.lock.Lock()
	defer v.lock.Unlock()
	one := &visit{}
	one.ctx, one.cancel = context.WithCancel(v.ended)
	v.active[one] = true
	v.joins++
	return one
}

func (v *visits) leave(one *visit) {
	v.lock.Lock()
	defer v.lock.Unlock()
	one.cancel()
	delete(v.active, one)
	v.idleSince = time.Now()
}

// dropClients closes the TV's connections: after a pause it opens a new one, from the right place.
func (v *visits) dropClients() {
	v.lock.Lock()
	defer v.lock.Unlock()
	for one := range v.active {
		one.cancel()
	}
}

func (v *visits) joined() int {
	v.lock.Lock()
	defer v.lock.Unlock()
	return v.joins
}

// reopened: the TV opened the stream after the moment since, and that connection is alive.
func (v *visits) reopened(since int) bool {
	v.lock.Lock()
	defer v.lock.Unlock()
	if v.joins <= since {
		return false
	}
	for one := range v.active {
		if one.ctx.Err() == nil { // the ones closed on a pause do not count
			return true
		}
	}
	return false
}

// idleFor: how long the TV has not been taking anything.
func (v *visits) idleFor() time.Duration {
	v.lock.Lock()
	defer v.lock.Unlock()
	if len(v.active) > 0 {
		return 0
	}
	return time.Since(v.idleSince)
}
