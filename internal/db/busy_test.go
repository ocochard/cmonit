package db

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Settings must hold on every pooled connection, not just the first one.
func TestPragmasApplyToEveryConnection(t *testing.T) {
	d, err := InitDB(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	ctx := context.Background()
	var conns []interface{ Close() error }
	for i := 0; i < 4; i++ {
		c, err := d.Conn(ctx) // held open, so the pool must open a new connection each time
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		var bt, fk int
		c.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&bt)
		c.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk)
		if bt != 5000 || fk != 1 {
			t.Errorf("conn %d: busy_timeout %d foreign_keys %d, want 5000 and 1", i, bt, fk)
		}
	}
	for _, c := range conns {
		c.Close()
	}
}

// A transaction that reads then writes used to fail at once with SQLITE_BUSY
// when another writer committed in between (deferred BEGIN).
func TestConcurrentReadThenWriteTransactions(t *testing.T) {
	d, err := InitDB(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.Exec(`CREATE TABLE zz (id INTEGER PRIMARY KEY, v INTEGER)`)
	d.Exec(`INSERT INTO zz VALUES (1, 0)`)

	var failed int64
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				tx, err := d.Begin()
				if err != nil {
					atomic.AddInt64(&failed, 1)
					continue
				}
				var v int
				tx.QueryRow(`SELECT v FROM zz WHERE id = 1`).Scan(&v)
				time.Sleep(time.Millisecond)
				if _, err := tx.Exec(`UPDATE zz SET v = v + 1 WHERE id = 1`); err != nil || tx.Commit() != nil {
					atomic.AddInt64(&failed, 1)
					tx.Rollback()
				}
			}
		}()
	}
	wg.Wait()

	var v int
	d.QueryRow(`SELECT v FROM zz`).Scan(&v)
	if failed != 0 || v != 8*40 {
		t.Fatalf("failed %d, counter %d, want 0 and %d", failed, v, 8*40)
	}
}
