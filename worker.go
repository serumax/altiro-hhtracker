package main

import (
	"database/sql"
	"log"
	"time"
)

// runWorkerOnce imports assistant metrics only. Silence, bot responses and tool
// calls cannot establish whether human work stopped, so it never closes HH.
func runWorkerOnce(db *sql.DB, cfg Config, now time.Time) error {
	if cfg.HumanReminderMinutes > 0 {
		if err := closeIdleCounters(db, now, time.Duration(cfg.HumanReminderMinutes)*time.Minute); err != nil {
			log.Printf("worker: closeIdleCounters: %v", err)
		}
	}
	if cfg.IngestEnabled {
		if n, err := ingestOpencode(db, cfg.OpencodeDBPath, now); err != nil {
			log.Printf("worker: ingestOpencode: %v", err)
		} else if n > 0 {
			log.Printf("worker: ingested %d opencode responses", n)
		}
		if n, err := ingestClaude(db, cfg.ClaudeProjectsDir, now); err != nil {
			log.Printf("worker: ingestClaude: %v", err)
		} else if n > 0 {
			log.Printf("worker: ingested %d claude responses", n)
		}
	}

	return nil
}

// startWorker runs runWorkerOnce on a ticker until the process exits.
func startWorker(db *sql.DB, cfg Config) {
	go func() {
		ticker := time.NewTicker(cfg.TickInterval)
		defer ticker.Stop()
		for range ticker.C {
			func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("worker: recovered from panic: %v", r)
					}
				}()
				if err := runWorkerOnce(db, cfg, time.Now()); err != nil {
					log.Printf("worker: runWorkerOnce: %v", err)
				}
			}()
		}
	}()
}

// closeIdleCounters stops every project stopwatch whose last human activity is
// older than idle, at that activity. It runs on the worker tick, so a stopwatch
// does not stay open for days when nobody writes again.
func closeIdleCounters(db *sql.DB, now time.Time, idle time.Duration) error {
	rows, err := db.Query(`SELECT scope, counter_entry_id, last_human_at FROM tracking_contexts WHERE counter_entry_id IS NOT NULL AND last_human_at IS NOT NULL`)
	if err != nil {
		return err
	}
	type run struct {
		scope string
		entry int64
		last  int64
	}
	var runs []run
	for rows.Next() {
		var r run
		if err := rows.Scan(&r.scope, &r.entry, &r.last); err != nil {
			rows.Close()
			return err
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, r := range runs {
		if now.UnixMilli()-r.last < idle.Milliseconds() {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if err := closeEntryAtTx(tx, r.entry, time.UnixMilli(r.last), counterIdleSummary); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.Exec(`UPDATE tracking_contexts SET counter_entry_id=NULL WHERE scope=?`, r.scope); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
