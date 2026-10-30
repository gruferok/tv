package tvlink

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Канал «панель ↔ ТВ» — единственный способ управлять приложением с ПК, поэтому
// здесь проверяем ровно то, что ломается тихо: неизвестные клавиши, устаревание
// зеркала и то, что очередь отдаёт команды по seq, а не все сразу.

func TestValidKeyKnown(t *testing.T) {
	// Набор — контракт с client/js/keys.js (docs/12 §5.2). Пропажа одной клавиши
	// означает, что с пульта/панели она перестанет работать.
	for _, k := range []string{"left", "right", "up", "down", "enter", "return",
		"play", "pause", "stop", "rew", "ff", "red", "green", "yellow", "blue",
		"tools", "info", "menu", "chup", "chdown", "exit", "home",
		"0", "1", "5", "9"} {
		if !ValidKey(k) {
			t.Errorf("ValidKey(%q) = false, а клавиша входит в контракт", k)
		}
	}
}

func TestValidKeyUnknown(t *testing.T) {
	for _, k := range []string{"", "power", "volup", "ENTER", "Enter", "play ", "seekt"} {
		if ValidKey(k) {
			t.Errorf("ValidKey(%q) = true, а такой клавиши нет", k)
		}
	}
}

func TestValidActionKnown(t *testing.T) {
	for _, a := range []string{"play", "pause", "resume", "stop", "seek",
		"next", "prev", "open", "back", "enter", "volume", "mute", "track",
		"toast", "reload", "report_state", "set_setting"} {
		if !ValidAction(a) {
			t.Errorf("ValidAction(%q) = false, а действие входит в контракт", a)
		}
	}
	if ValidAction("shutdown") {
		t.Error("ValidAction(\"shutdown\") = true — такого действия нет")
	}
}

func TestPushKeyRejectsUnknown(t *testing.T) {
	h := New(nil, time.Minute, 10)
	if _, err := h.PushKey("power", 0); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("PushKey(неизвестная) вернул %v, ожидался ErrUnknownKey", err)
	}
}

func TestPushKeyClampsHold(t *testing.T) {
	h := New(nil, time.Minute, 10)
	// Удержание ограничиваем: панель может прислать что угодно, а ТВ нельзя
	// вешать на секунды — пусть лучше короткое нажатие.
	cmd, err := h.PushKey("enter", 999999)
	if err != nil {
		t.Fatalf("PushKey: %v", err)
	}
	if cmd.HoldMS != 10000 {
		t.Fatalf("HoldMS = %d, ожидалось обрезание до 10000", cmd.HoldMS)
	}
	if _, err := h.PushKey("enter", -5); err != nil {
		t.Fatalf("PushKey с отрицательным hold: %v", err)
	}
}

func TestWaitReturnsOnlyNewCommands(t *testing.T) {
	h := New(nil, time.Minute, 10)
	ctx := context.Background()

	first, err := h.PushKey("enter", 0)
	if err != nil {
		t.Fatalf("PushKey: %v", err)
	}
	cmds, err := h.Wait(ctx, 0, time.Second)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(cmds) != 1 || cmds[0].Seq != first.Seq {
		t.Fatalf("Wait(since=0) = %+v, ожидалась одна команда seq=%d", cmds, first.Seq)
	}
	// Повторный запрос с тем же since должен вернуть ту же команду (приложение
	// могло не получить ответ), а с since=seq — ничего.
	again, err := h.Wait(ctx, 0, time.Second)
	if err != nil || len(again) != 1 {
		t.Fatalf("Wait(since=0) повторно = %+v, %v", again, err)
	}
	none, err := h.Wait(ctx, first.Seq, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("Wait(since=seq): %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("Wait(since=seq) = %+v, ожидалось пусто", none)
	}
}

func TestWaitWithSeqDetectsRestartedServerCursor(t *testing.T) {
	h := New(nil, time.Minute, 10)
	started := time.Now()
	cmds, seq, err := h.WaitWithSeq(context.Background(), 42, time.Hour)
	if err != nil || len(cmds) != 0 || seq != 0 {
		t.Fatalf("WaitWithSeq after restart = cmds=%+v seq=%d err=%v", cmds, seq, err)
	}
	if time.Since(started) > 100*time.Millisecond {
		t.Fatal("cursor ahead of server sequence should return immediately")
	}
}

func TestCommandSequenceWrapsWithinCursorLimit(t *testing.T) {
	h := New(nil, time.Minute, 10)
	h.mu.Lock()
	h.seq = MaxCommandCursor
	h.queue = []Command{{Seq: MaxCommandCursor, Key: "enter", At: time.Now()}}
	h.mu.Unlock()

	cmd, err := h.PushKey("left", 0)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Seq != 1 || h.Stats().Queued != 1 {
		t.Fatalf("wrapped command = %+v, stats=%+v", cmd, h.Stats())
	}
	cmds, seq, err := h.WaitWithSeq(context.Background(), MaxCommandCursor, time.Hour)
	if err != nil || len(cmds) != 0 || seq != 1 {
		t.Fatalf("stale cursor response = cmds=%+v seq=%d err=%v", cmds, seq, err)
	}
	cmds, seq, err = h.WaitWithSeq(context.Background(), 0, time.Second)
	if err != nil || len(cmds) != 1 || cmds[0].Seq != 1 || seq != 1 {
		t.Fatalf("reset cursor response = cmds=%+v seq=%d err=%v", cmds, seq, err)
	}
}

func TestStateStale(t *testing.T) {
	h := New(nil, time.Minute, 10)
	_, has, stale := h.State()
	if has || !stale {
		t.Fatalf("до первого состояния: has=%v stale=%v, ожидалось has=false stale=true", has, stale)
	}
	h.SetState(State{
		App:       AppState{Version: "1.4.0", Screen: "home"},
		UI:        UIState{FocusLabel: "Дюна", ListIndex: 2, ListTotal: 20},
		Net:       NetState{RttMs: 3, OrcReachable: true},
		Accepting: true,
	})
	st, has, stale := h.State()
	if !has || stale {
		t.Fatalf("после свежего состояния: has=%v stale=%v, ожидалось has=true stale=false", has, stale)
	}
	if st.App.Screen != "home" {
		t.Fatalf("экран = %q, ожидался home", st.App.Screen)
	}
	if st.UI.ListIndex+1 != 3 || st.UI.ListTotal != 20 {
		t.Fatalf("позиция в списке = %d/%d, ожидалось 3/20", st.UI.ListIndex+1, st.UI.ListTotal)
	}
}
