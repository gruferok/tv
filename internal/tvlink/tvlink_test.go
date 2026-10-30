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

// TestWaitSinceAheadAfterRestart — после перезапуска orc счётчик seq начинается
// заново, а приложение на ТВ присылает since=<старый N> и ждёт номеров больше N.
// Без нормализации оно не получало НИ ОДНОЙ команды до собственного перезапуска:
// человек видел «панель не управляет ТВ», хотя /tv/state работал (находка 34).
func TestWaitSinceAheadAfterRestart(t *testing.T) {
	h := New(nil, time.Minute, 10)
	cmd, err := h.PushKey("left", 0)
	if err != nil {
		t.Fatalf("PushKey: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := h.Wait(ctx, cmd.Seq+500, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(got) != 1 || got[0].Seq != cmd.Seq {
		t.Fatalf("since впереди счётчика: получено %+v, ожидалась команда seq=%d", got, cmd.Seq)
	}
	// Законный since по-прежнему отсекает уже полученное.
	got, err = h.Wait(ctx, cmd.Seq, 50*time.Millisecond)
	if err != nil || len(got) != 0 {
		t.Fatalf("since=%d: получено %+v, %v; ожидалась пустая пачка", cmd.Seq, got, err)
	}
}

// TestEpochIdentifiesRun — эпоха своя у каждого запуска очереди и не пустая:
// по ней клиент отличает «команд не было» от «счётчик перезапустился».
func TestEpochIdentifiesRun(t *testing.T) {
	a, b := New(nil, time.Minute, 10), New(nil, time.Minute, 10)
	if a.Epoch() == "" {
		t.Fatal("эпоха пустая — клиенту нечем заметить перезапуск")
	}
	if a.Epoch() == b.Epoch() {
		t.Fatalf("два запуска дали одинаковую эпоху %q", a.Epoch())
	}
	if len(a.Epoch()) != 8 {
		t.Errorf("эпоха %q: ожидалось 8 hex-символов", a.Epoch())
	}
}

// TestStatsDistinguishesDelivered — DeliveredSeq должен отличаться от Total,
// пока команда не забрана: раньше оба равнялись h.seq, и метрика не отвечала
// на вопрос «дошло ли до ТВ» (находка 35).
func TestStatsDistinguishesDelivered(t *testing.T) {
	h := New(nil, time.Minute, 10)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := h.PushKey("up", 0); err != nil {
			t.Fatalf("PushKey: %v", err)
		}
	}
	if st := h.Stats(); st.DeliveredSeq != 0 || st.Total != 3 {
		t.Fatalf("до выдачи: delivered=%d total=%d, ожидалось 0/3", st.DeliveredSeq, st.Total)
	}
	if _, err := h.Wait(ctx, 0, 50*time.Millisecond); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if st := h.Stats(); st.DeliveredSeq != 3 || st.Total != 3 {
		t.Fatalf("после выдачи: delivered=%d total=%d, ожидалось 3/3", st.DeliveredSeq, st.Total)
	}
}
