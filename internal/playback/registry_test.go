package playback

import (
	"sync"
	"testing"
)

// TestRegistryGetReturnsCopy — реестр не отдаёт внутренний указатель.
//
// Регрессия (ревью 5 #22 / 6 / 9 / 10, rev/2.md X-11): Get возвращал *Session
// после отпускания RLock, и читатели (PositionSec/State/Dropped) читали поля
// сессии, пока heartbeat менял их — гонка данных.
func TestRegistryGetReturnsCopy(t *testing.T) {
	r := NewRegistry(nil)
	created := r.New(Session{Mode: "direct", SourceType: "file"})
	got, ok := r.Get(created.ID)
	if !ok {
		t.Fatalf("сессия %s не найдена", created.ID)
	}
	got.PositionSec = 999
	got.State = "скандинавия"
	again, ok := r.Get(created.ID)
	if !ok {
		t.Fatalf("сессия %s пропала", created.ID)
	}
	if again.PositionSec == 999 || again.State == "скандинавия" {
		t.Fatalf("Get отдал внутренний указатель: %+v", again)
	}
}

// TestRegistryUpdateReturnsCopy — то же для Update.
func TestRegistryUpdateReturnsCopy(t *testing.T) {
	r := NewRegistry(nil)
	created := r.New(Session{Mode: "direct"})
	updated, ok := r.Update(created.ID, func(s *Session) { s.PositionSec = 42 })
	if !ok {
		t.Fatalf("сессия %s не найдена", created.ID)
	}
	if updated.PositionSec != 42 {
		t.Fatalf("Update вернул позицию %v, ожидалось 42", updated.PositionSec)
	}
	updated.PositionSec = 777
	again, _ := r.Get(created.ID)
	if again.PositionSec != 42 {
		t.Fatalf("Update отдал внутренний указатель: %v", again.PositionSec)
	}
}

// TestRegistryNewReturnsCopy — создание сессии тоже не отдаёт внутренний объект.
func TestRegistryNewReturnsCopy(t *testing.T) {
	r := NewRegistry(nil)
	created := r.New(Session{Mode: "direct"})
	created.StreamURL = "http://127.0.0.1:8002/file?id=1"
	stored, ok := r.Get(created.ID)
	if !ok {
		t.Fatalf("сессия %s не найдена", created.ID)
	}
	if stored.StreamURL != "" {
		t.Fatalf("New отдал внутренний объект: %q", stored.StreamURL)
	}
}

// TestRegistryConcurrentAccess — реестр должен быть безопасен при параллельной
// работе API, heartbeat-ов и сборщика сессий.
//
// Проверяется детектором гонок (go test -race): без него тест просто убеждается,
// что счётчик сессий сходится.
func TestRegistryConcurrentAccess(t *testing.T) {
	r := NewRegistry(nil)
	// Одна сессия на всех: гонка возникает именно тогда, когда читатель и
	// писатель работают с ОДНИМ и тем же объектом.
	created := r.New(Session{Mode: "direct"})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				r.Update(created.ID, func(s *Session) {
					s.PositionSec = float64(j)
					s.State = "playing"
					s.Dropped = j
				})
				if got, ok := r.Get(created.ID); ok {
					_ = got.PositionSec
					_ = got.State
					_ = got.Dropped
				}
				_ = r.List()
			}
		}()
	}
	wg.Wait()
	got, ok := r.Get(created.ID)
	if !ok {
		t.Fatalf("сессия %s пропала", created.ID)
	}
	if got.LastSeen.IsZero() {
		t.Fatalf("время последнего heartbeat не обновилось")
	}
}
