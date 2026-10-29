package execx

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestHelperSleeper — не тест, а «дочерний процесс»: тестовый бинарник запускается
// сам собой с этим фильтром и спит, пока его не остановят. Так тесты супервизора
// не зависят от наличия ffmpeg/timeout в системе (в т.ч. на Windows).
func TestHelperSleeper(t *testing.T) {
	if os.Getenv("EXECX_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

func sleeperCmd(key string) Cmd {
	return Cmd{
		Name: "ffmpeg",
		Key:  key,
		Path: os.Args[0],
		Args: []string{"-test.run=TestHelperSleeper"},
		Env:  []string{"EXECX_HELPER=1"},
	}
}

func waitCount(t *testing.T, s *Supervisor, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s.Count() == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("в реестре %d процессов, ожидалось %d", s.Count(), want)
}

// TestSupervisorAllowsSeveralSameBinary — блокер B-3 (ревью 29.10.2026): ключом был
// c.Name, поэтому второй ffmpeg для второй HLS-сессии падал с «уже запущен», и
// одновременно смотреть могли только одну локальную раздачу.
func TestSupervisorAllowsSeveralSameBinary(t *testing.T) {
	s := New(nil)
	defer s.StopAll(2 * time.Second)

	p1, err := s.Start(context.Background(), sleeperCmd("s_aaaa"))
	if err != nil {
		t.Fatalf("первый Start: %v", err)
	}
	p2, err := s.Start(context.Background(), sleeperCmd("s_bbbb"))
	if err != nil {
		t.Fatalf("второй Start с тем же Name = \"ffmpeg\": %v", err)
	}
	if p1.Key != "s_aaaa" || p2.Key != "s_bbbb" {
		t.Fatalf("ключи процессов: %q, %q", p1.Key, p2.Key)
	}
	waitCount(t, s, 2)

	// Дубль того же ключа по-прежнему запрещён: два ffmpeg на одну сессию пишут
	// в один каталог кэша и ломают плейлист.
	if _, err := s.Start(context.Background(), sleeperCmd("s_aaaa")); err == nil {
		t.Fatal("Start с занятым ключом не вернул ошибку")
	} else if !strings.Contains(err.Error(), "уже") {
		t.Fatalf("неожиданная ошибка дубля: %v", err)
	}

	if err := p1.Stop(2 * time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitCount(t, s, 1)
	if _, ok := s.Get("s_aaaa"); ok {
		t.Fatal("завершённый процесс остался в реестре")
	}
	if _, ok := s.Get("s_bbbb"); !ok {
		t.Fatal("выход одного процесса удалил запись другого")
	}

	// Последовательный перезапуск под тем же ключом должен работать: клиент
	// закрывает сессию и тут же открывает её заново.
	if _, err := s.Start(context.Background(), sleeperCmd("s_aaaa")); err != nil {
		t.Fatalf("перезапуск под тем же ключом: %v", err)
	}
	waitCount(t, s, 2)
}

// TestSupervisorEmptyKeyFallsBackToName — старые вызовы (torrserver, sing-box) задают
// только Name, и защита от дублей для них должна сохраниться.
func TestSupervisorEmptyKeyFallsBackToName(t *testing.T) {
	s := New(nil)
	defer s.StopAll(2 * time.Second)
	cmd := sleeperCmd("")
	cmd.Key = ""
	if _, err := s.Start(context.Background(), cmd); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, ok := s.Get("ffmpeg"); !ok {
		t.Fatal("процесс без Key не зарегистрирован под Name")
	}
	if _, err := s.Start(context.Background(), cmd); err == nil {
		t.Fatal("второй Start под тем же Name не вернул ошибку")
	}
}
