package booking

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// evening is 16:00 Bangkok time one week from today: always in the future,
// inside opening hours, and within the booking window.
var evening = func() time.Time {
	d := time.Now().In(Bangkok).AddDate(0, 0, 7)
	return time.Date(d.Year(), d.Month(), d.Day(), 16, 0, 0, 0, Bangkok)
}()

// rush starts n goroutines that all try to book the same table for the same
// time, releases them at the same instant, and returns how many succeeded.
func rush(s Store, n int) int64 { return rushTable(s, 1, n) }

// rushTable is rush for any table id.
func rushTable(s Store, table, n int) int64 {
	var ok int64
	var ready, done sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < n; i++ {
		ready.Add(1)
		done.Add(1)
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-start // wait here until every goroutine is lined up
			_, err := s.Book(context.Background(), Request{TableID: table, Name: fmt.Sprintf("player-%d", i), PartySize: 2, Start: evening, End: evening.Add(3 * time.Hour)})
			if err == nil {
				atomic.AddInt64(&ok, 1)
			}
		}(i)
	}

	ready.Wait()
	close(start)
	done.Wait()
	return ok
}

// This test passes when the bug happens: it shows the naive store letting
// several people book the same table at once.
func TestNaiveStoreDoubleBooks(t *testing.T) {
	s := NewNaiveStore()
	got := rush(s, 100)
	t.Logf("naive store: %d of 100 requests booked table 1 for the same evening", got)
	if got <= 1 {
		t.Fatalf("expected the naive store to double-book, but only %d booking went through", got)
	}
}

func TestSafeStoreBooksOnce(t *testing.T) {
	s := NewSafeStore()
	got := rush(s, 100)
	t.Logf("safe store: %d of 100 requests booked table 1 for the same evening", got)
	if got != 1 {
		t.Fatalf("expected exactly 1 booking, got %d", got)
	}
	list, _ := s.List(context.Background(), 1)
	if n := len(list); n != 1 {
		t.Fatalf("expected 1 stored booking, got %d", n)
	}
}

func TestSafeStoreRules(t *testing.T) {
	h := time.Hour
	cases := []struct {
		name       string
		table      int
		start, end time.Time
		want       error
	}{
		{"first booking", 1, evening, evening.Add(3 * h), nil},
		{"same time", 1, evening, evening.Add(3 * h), ErrConflict},
		{"starts inside", 1, evening.Add(h), evening.Add(4 * h), ErrConflict},
		{"covers it", 1, evening.Add(-h), evening.Add(5 * h), ErrConflict},
		{"ends exactly when it starts", 1, evening.Add(-2 * h), evening, nil},
		{"starts exactly when it ends", 1, evening.Add(3 * h), evening.Add(4 * h), nil},
		{"other table same time", 2, evening, evening.Add(3 * h), nil},
		{"end before start", 3, evening, evening.Add(-h), ErrInvalidTime},
		{"zero length", 3, evening, evening, ErrInvalidTime},
	}

	s := NewSafeStore()
	for _, c := range cases {
		_, err := s.Book(context.Background(), Request{TableID: c.table, Name: "x", PartySize: 2, Start: c.start, End: c.end})
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

// Many goroutines hammer 20 tables for the same evening. After the first
// booking per table, every call is a rejected request, so this measures how
// fast the lock lets requests through when everyone wants the same tables.
func BenchmarkSafeStoreContended(b *testing.B) {
	s := NewSafeStore()
	var n int64
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			i := atomic.AddInt64(&n, 1)
			s.Book(context.Background(), Request{TableID: int(i % 20), Name: "bench", PartySize: 2, Start: evening, End: evening.Add(3 * time.Hour)})
		}
	})
}
