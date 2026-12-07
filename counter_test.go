package main

import (
	"database/sql"
	"testing"
	"time"
)

// Helpers shared by the tracking tests.

func humanEvent(project, chat, event string) TrackingInput {
	return TrackingInput{Project: project, Client: "test", Chat: chat, EventID: event, EventType: "human_prompt", ConfirmedHuman: true, Root: true}
}

func trackAt(t *testing.T, db *sql.DB, input TrackingInput, now time.Time) TrackingResult {
	t.Helper()
	result, err := trackProject(db, input, now, counterIdleLimit)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func initializeAt(t *testing.T, db *sql.DB, project string, now time.Time) TrackingResult {
	t.Helper()
	input := humanEvent(project, "first-chat", "init-"+project)
	input.Action = "initialize"
	result := trackAt(t, db, input, now)
	if !result.Initialized || result.Pending != "" {
		t.Fatalf("initialization: %+v", result)
	}
	return result
}

// counterIdleLimit is the inactivity after which a stopwatch stops by itself.
const counterIdleLimit = 30 * time.Minute

type entryRow struct {
	descripcion string
	inicio      string
	fin         sql.NullString
	estado      string
	duracion    sql.NullFloat64
	resumen     sql.NullString
}

func entriesOf(t *testing.T, db *sql.DB, project string) []entryRow {
	t.Helper()
	rows, err := db.Query(`SELECT descripcion, inicio, fin, estado, duracion_hh, resumen FROM entries WHERE proyecto=? ORDER BY id`, project)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []entryRow
	for rows.Next() {
		var e entryRow
		if err := rows.Scan(&e.descripcion, &e.inicio, &e.fin, &e.estado, &e.duracion, &e.resumen); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func stamp(at time.Time) string { return at.Local().Format(tsLayout) }

func countersOf(entries []entryRow) []entryRow {
	var out []entryRow
	for _, e := range entries {
		if e.descripcion == counterDescripcion {
			out = append(out, e)
		}
	}
	return out
}

// The stopwatch of a project starts with its first confirmed human event.

// The initialization is the chat's first confirmed human event, so it starts the stopwatch.
func TestCounterStartsOnInitializationOfProject(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)

	input := humanEvent("dashboard", "first-chat", "init-dashboard")
	input.Action = "initialize"
	result := trackAt(t, db, input, t0)
	if !result.Initialized || !result.CounterStarted {
		t.Fatalf("initialization should start the stopwatch: %+v", result)
	}
	counters := countersOf(entriesOf(t, db, "dashboard"))
	if len(counters) != 1 || counters[0].estado != "abierto" || counters[0].inicio != stamp(t0) {
		t.Fatalf("expected one open stopwatch entry starting at initialization: %+v", counters)
	}
}

// Later human events keep the running stopwatch; they do not start another one.
func TestCounterKeepsRunningAcrossLaterHumanEvents(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)

	result := trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0.Add(time.Minute))
	if result.CounterStarted {
		t.Fatalf("a running stopwatch must not start again: %+v", result)
	}
	counters := countersOf(entriesOf(t, db, "dashboard"))
	if len(counters) != 1 || counters[0].estado != "abierto" || counters[0].inicio != stamp(t0) {
		t.Fatalf("expected the initialization stopwatch to keep running: %+v", counters)
	}
}

func TestCounterDoesNotStartForUninitializedProject(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)

	result := trackAt(t, db, humanEvent("nuevo", "chat-a", "e1"), t0)
	if result.CounterStarted || len(countersOf(entriesOf(t, db, "nuevo"))) != 0 {
		t.Fatalf("an uninitialized project must not start a stopwatch: %+v", result)
	}
	if result.Pending != "initialize" {
		t.Fatalf("an uninitialized project must still ask for its initialization once: %+v", result)
	}
}

func TestCounterDoesNotRestartWhileItIsRunning(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0.Add(time.Minute))

	result := trackAt(t, db, humanEvent("dashboard", "chat-a", "e2"), t0.Add(5*time.Minute))
	if result.CounterStarted {
		t.Fatalf("a running stopwatch must not start again: %+v", result)
	}
	if n := len(countersOf(entriesOf(t, db, "dashboard"))); n != 1 {
		t.Fatalf("expected one stopwatch entry, got %d", n)
	}
}

// Inactivity stops the stopwatch at the last human activity, never at the
// moment it is noticed.

func TestCounterStopsAtLastActivityAfterIdleLimit(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)
	last := t0.Add(10 * time.Minute)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e2"), last)

	// Thirty minutes after the last activity, the worker closes the run there.
	if err := closeIdleCounters(db, last.Add(counterIdleLimit+time.Minute), counterIdleLimit); err != nil {
		t.Fatal(err)
	}
	counters := countersOf(entriesOf(t, db, "dashboard"))
	if len(counters) != 1 || counters[0].estado != "cerrado" {
		t.Fatalf("idle stopwatch should be closed: %+v", counters)
	}
	if !counters[0].fin.Valid || counters[0].fin.String != stamp(last) {
		t.Fatalf("idle stopwatch must close at the last activity %s, got %+v", stamp(last), counters[0].fin)
	}
	if !counters[0].duracion.Valid || counters[0].duracion.Float64 <= 0 {
		t.Fatalf("closed stopwatch must have duration, got %+v", counters[0].duracion)
	}
}

func TestCounterKeepsRunningBeforeIdleLimit(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)

	if err := closeIdleCounters(db, t0.Add(counterIdleLimit-time.Minute), counterIdleLimit); err != nil {
		t.Fatal(err)
	}
	counters := countersOf(entriesOf(t, db, "dashboard"))
	if len(counters) != 1 || counters[0].estado != "abierto" {
		t.Fatalf("stopwatch must keep running before the idle limit: %+v", counters)
	}
}

func TestCounterRestartsOnNextHumanEventAfterIdleStop(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)
	if err := closeIdleCounters(db, t0.Add(counterIdleLimit+time.Minute), counterIdleLimit); err != nil {
		t.Fatal(err)
	}

	back := t0.Add(8 * time.Hour)
	result := trackAt(t, db, humanEvent("dashboard", "chat-a", "e2"), back)
	if !result.CounterStarted {
		t.Fatalf("returning after an idle stop must start a new run: %+v", result)
	}
	counters := countersOf(entriesOf(t, db, "dashboard"))
	if len(counters) != 2 || counters[0].estado != "cerrado" || counters[1].estado != "abierto" || counters[1].inicio != stamp(back) {
		t.Fatalf("expected a closed run and a new open run starting at return: %+v", counters)
	}
}

// "Ya terminamos" is the stop action: the stopwatch ends at that moment.

func TestStopActionEndsTheStopwatchNow(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)

	stop := humanEvent("dashboard", "chat-a", "e2")
	stop.Action = "stop"
	stopAt := t0.Add(12 * time.Minute)
	trackAt(t, db, stop, stopAt)

	counters := countersOf(entriesOf(t, db, "dashboard"))
	if len(counters) != 1 || counters[0].estado != "cerrado" {
		t.Fatalf("stop must close the stopwatch: %+v", counters)
	}
	if counters[0].fin.String != stamp(stopAt) {
		t.Fatalf("stop must close at the moment it was said, got %s", counters[0].fin.String)
	}
	if !counters[0].duracion.Valid || counters[0].duracion.Float64 < 0.19 || counters[0].duracion.Float64 > 0.21 {
		t.Fatalf("12 minutes must be 0.2 hours, got %+v", counters[0].duracion)
	}
}

func TestStopActionWithoutRunningStopwatchChangesNothing(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)

	stop := humanEvent("dashboard", "chat-a", "e1")
	stop.Action = "stop"
	trackAt(t, db, stop, t0.Add(time.Minute))
	// A second stop finds nothing running and changes nothing.
	again := humanEvent("dashboard", "chat-a", "e2")
	again.Action = "stop"
	trackAt(t, db, again, t0.Add(2*time.Minute))

	counters := countersOf(entriesOf(t, db, "dashboard"))
	if len(counters) != 1 || counters[0].estado != "cerrado" || counters[0].fin.String != stamp(t0.Add(time.Minute)) {
		t.Fatalf("the second stop must not create or change entries: %+v", counters)
	}
}

func TestStopActionIsRefusedWithoutConfirmedHuman(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)

	bot := humanEvent("dashboard", "chat-a", "e2")
	bot.ConfirmedHuman = false
	bot.Action = "stop"
	if _, err := trackProject(db, bot, t0.Add(time.Minute), counterIdleLimit); err == nil {
		t.Fatal("stop from an unconfirmed event must be refused")
	}
	if counters := countersOf(entriesOf(t, db, "dashboard")); len(counters) != 1 || counters[0].estado != "abierto" {
		t.Fatalf("refused stop must not close the stopwatch: %+v", counters)
	}
}

// Each project has its own stopwatch, so two projects run in parallel.

func TestEachProjectRunsItsOwnStopwatch(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	initializeAt(t, db, "santo-tomas", t0)

	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)
	trackAt(t, db, humanEvent("santo-tomas", "chat-b", "e2"), t0.Add(time.Minute))

	if n := len(countersOf(entriesOf(t, db, "dashboard"))); n != 1 {
		t.Fatalf("dashboard should have one stopwatch, got %d", n)
	}
	if n := len(countersOf(entriesOf(t, db, "santo-tomas"))); n != 1 {
		t.Fatalf("santo-tomas should have one stopwatch, got %d", n)
	}
	if err := closeIdleCounters(db, t0.Add(counterIdleLimit+time.Minute), counterIdleLimit); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"dashboard", "santo-tomas"} {
		if c := countersOf(entriesOf(t, db, p)); len(c) != 1 || c[0].estado != "cerrado" {
			t.Fatalf("%s stopwatch should close on its own: %+v", p, c)
		}
	}
}

// The stopwatch never asks questions: no continuity claim, however long the gap.

func TestLongGapNeverRaisesAQuestion(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)
	if err := closeIdleCounters(db, t0.Add(3*time.Hour), counterIdleLimit); err != nil {
		t.Fatal(err)
	}

	result := trackAt(t, db, humanEvent("dashboard", "chat-a", "e2"), t0.Add(3*time.Hour))
	if result.Ask || result.Pending != "" {
		t.Fatalf("a gap must not ask anything: %+v", result)
	}
}

// The stopwatch entry is not a task: it does not appear in task_ids.

func TestCounterEntryIsNotListedAsTask(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	taskID, _, err := insertOpen(db, "tarea manual", "dashboard")
	if err != nil {
		t.Fatal(err)
	}

	result := trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)
	if len(result.TaskIDs) != 1 || result.TaskIDs[0] != taskID {
		t.Fatalf("task_ids must list only manual tasks, got %+v", result.TaskIDs)
	}
}

// Replays of the same event never start or stop anything twice.

func TestReplayedEventDoesNotRestartCounter(t *testing.T) {
	db := openTestDB(t)
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local)
	initializeAt(t, db, "dashboard", t0)
	trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0)

	result := trackAt(t, db, humanEvent("dashboard", "chat-a", "e1"), t0.Add(time.Minute))
	if !result.Replay || result.CounterStarted {
		t.Fatalf("replayed event must not start a stopwatch: %+v", result)
	}
	if n := len(countersOf(entriesOf(t, db, "dashboard"))); n != 1 {
		t.Fatalf("expected one stopwatch entry, got %d", n)
	}
}

func boolPtr(b bool) *bool { return &b }
