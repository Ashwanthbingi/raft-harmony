package raft

import (
	"sync"
	"testing"
)

func TestEventOrderAndConcurrentUnsubscribe(t *testing.T) {
	events := NewEventLog("events", 512)
	id, ch := events.Subscribe(500)
	var workers sync.WaitGroup
	for producer := 0; producer < 4; producer++ {
		workers.Go(func() {
			for count := 0; count < 100; count++ {
				events.Emit(EventCommit, SeverityInfo, 1, "commit", nil)
			}
		})
	}
	workers.Go(func() {
		for count := 0; count < 400; count++ {
			subscriber, _ := events.Subscribe(1)
			events.Unsubscribe(subscriber)
		}
	})
	workers.Wait()
	events.Unsubscribe(id)
	var last uint64
	for event := range ch {
		if event.Seq != last+1 {
			t.Fatalf("noncontiguous stream %d after %d", event.Seq, last)
		}
		last = event.Seq
	}
	if last != 400 || events.SubscriberCount() != 0 {
		t.Fatalf("last=%d subscribers=%d", last, events.SubscriberCount())
	}
}
