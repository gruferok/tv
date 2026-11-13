package dns

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"orc/internal/config"
	orcnet "orc/internal/net"
	"orc/internal/store"
)

func buildUpstreamReply(rawQuery []byte, ip4 [4]byte, ttl uint32) []byte {
	q, err := ParseQuery(rawQuery)
	if err != nil {
		return nil
	}
	return BuildResponse(rawQuery, q, RCodeNoError, false, []ARecord{{IPv4: ip4, TTL: ttl}})
}

func TestHandlePacketAllowCIDRAndOrcLocal(t *testing.T) {
	cfg := config.Default()
	cfg.DNS.Enabled = true
	cfg.DNS.AllowCIDR = []string{"192.168.1.0/24"}

	srv := NewServer(cfg, nil, nil, nil, &Options{
		LANIPFunc: func() string { return "192.168.1.60" },
		Upstream: func(_ context.Context, _ string, q []byte) ([]byte, error) {
			return buildUpstreamReply(q, [4]byte{93, 184, 216, 34}, 120), nil
		},
	})

	queryA, err := BuildQueryPacket(0x1001, "orc.local", QTypeA)
	if err != nil {
		t.Fatalf("BuildQueryPacket: %v", err)
	}

	// Внешний клиент вне allowCidr получает REFUSED.
	extResp := srv.HandlePacket(context.Background(), net.ParseIP("203.0.113.9"), queryA)
	if rc, ok := PacketRCode(extResp); !ok || rc != RCodeRefused {
		t.Fatalf("внешний клиент должен получить REFUSED, получено rc=%d ok=%v", rc, ok)
	}

	// Клиент из LAN получает A-запись для orc.local.
	lanResp := srv.HandlePacket(context.Background(), net.ParseIP("192.168.1.60"), queryA)
	if rc, ok := PacketRCode(lanResp); !ok || rc != RCodeNoError {
		t.Fatalf("LAN клиент должен получить NOERROR для orc.local, получено rc=%d", rc)
	}
	if gotIP := ExtractFirstIPv4(lanResp); gotIP != "192.168.1.60" {
		t.Fatalf("orc.local A = %q, ожидался 192.168.1.60", gotIP)
	}

	// Loopback также разрешён, а AAAA на orc.local отдаёт пустой NOERROR (NODATA).
	queryAAAA, err := BuildQueryPacket(0x1002, "orc.local", QTypeAAAA)
	if err != nil {
		t.Fatalf("BuildQueryPacket AAAA: %v", err)
	}
	aaaaResp := srv.HandlePacket(context.Background(), net.ParseIP("127.0.0.1"), queryAAAA)
	if rc, ok := PacketRCode(aaaaResp); !ok || rc != RCodeNoError {
		t.Fatalf("orc.local AAAA должен вернуть NOERROR, получено rc=%d", rc)
	}
	if an := binary.BigEndian.Uint16(aaaaResp[6:8]); an != 0 {
		t.Fatalf("orc.local AAAA должен вернуть 0 ответов, получено %d", an)
	}
}

func TestHandlePacketBlocklistAndStoreLog(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "orc.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Default()
	cfg.DNS.Enabled = true
	cfg.DNS.Blocklist = []string{"ads", "telemetry", "tracker.example"}
	cfg.Log.ConnectionsLog = true

	srv := NewServer(cfg, st, nil, nil, &Options{
		Upstream: func(_ context.Context, _ string, q []byte) ([]byte, error) {
			return buildUpstreamReply(q, [4]byte{1, 1, 1, 1}, 120), nil
		},
	})

	for _, blocked := range []string{"ads.video.org", "sub.tracker.example", "TRACKER.EXAMPLE"} {
		q, qerr := BuildQueryPacket(0x2001, blocked, QTypeA)
		if qerr != nil {
			t.Fatalf("BuildQueryPacket(%s): %v", blocked, qerr)
		}
		resp := srv.HandlePacket(context.Background(), net.ParseIP("192.168.1.60"), q)
		if rc, ok := PacketRCode(resp); !ok || rc != RCodeNXDomain {
			t.Fatalf("домен %s должен резаться NXDOMAIN, получено rc=%d", blocked, rc)
		}
	}

	// Домен downloads.org содержит подстроку "ads", но не метку "ads" — не должен блокироваться.
	qGood, err := BuildQueryPacket(0x2002, "downloads.org", QTypeA)
	if err != nil {
		t.Fatal(err)
	}
	goodResp := srv.HandlePacket(context.Background(), net.ParseIP("192.168.1.60"), qGood)
	if rc, ok := PacketRCode(goodResp); !ok || rc != RCodeNoError {
		t.Fatalf("downloads.org не должен попадать под метку ads: rc=%d", rc)
	}

	snap := srv.StatusSnapshot()
	if snap.Blocked24h != 3 {
		t.Fatalf("Blocked24h = %d, ожидалось 3", snap.Blocked24h)
	}
	logs, err := st.Net.Connections(context.Background(), 10, "block")
	if err != nil || len(logs) != 3 {
		t.Fatalf("в БД ожидалось 3 записи блокировки DNS: err=%v len=%d", err, len(logs))
	}
}

func TestHandlePacketCacheTTLAndKillSwitch(t *testing.T) {
	cfg := config.Default()
	cfg.DNS.Enabled = true
	cfg.DNS.CacheSec = 120

	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	var upstreamCalls atomic.Int32
	ks := orcnet.NewKillSwitch(true, orcnet.ActionStopServices)

	srv := NewServer(cfg, nil, nil, ks, &Options{
		Now: func() time.Time { return now },
		Upstream: func(_ context.Context, _ string, q []byte) ([]byte, error) {
			upstreamCalls.Add(1)
			return buildUpstreamReply(q, [4]byte{93, 184, 216, 34}, 60), nil
		},
	})

	q1, _ := BuildQueryPacket(0x3001, "example.com", QTypeA)
	r1 := srv.HandlePacket(context.Background(), net.ParseIP("192.168.1.60"), q1)
	if binary.BigEndian.Uint16(r1[0:2]) != 0x3001 || upstreamCalls.Load() != 1 {
		t.Fatalf("первый запрос должен уйти в апстрим: calls=%d", upstreamCalls.Load())
	}

	// Повторный запрос с другим TxID попадает в кэш и переписывает TxID.
	q2, _ := BuildQueryPacket(0x4455, "EXAMPLE.COM", QTypeA)
	r2 := srv.HandlePacket(context.Background(), net.ParseIP("192.168.1.60"), q2)
	if binary.BigEndian.Uint16(r2[0:2]) != 0x4455 || upstreamCalls.Load() != 1 {
		t.Fatalf("второй запрос должен обслужиться из кэша с TxID 0x4455: id=0x%x calls=%d",
			binary.BigEndian.Uint16(r2[0:2]), upstreamCalls.Load())
	}
	if st := srv.StatusSnapshot(); st.CacheEntries != 1 || st.CacheHitRate <= 0 {
		t.Fatalf("статистика кэша некорректна: %+v", st)
	}

	// Истечение TTL приводит к повторному обращению в апстрим.
	now = now.Add(61 * time.Second)
	_ = srv.HandlePacket(context.Background(), net.ParseIP("192.168.1.60"), q1)
	if upstreamCalls.Load() != 2 {
		t.Fatalf("после истечения TTL ожидался повторный вызов апстрима, calls=%d", upstreamCalls.Load())
	}

	// Сработавший kill-switch режет внешние имена, но не ломает orc.local.
	ks.Trip("тест утечки")
	rBlocked := srv.HandlePacket(context.Background(), net.ParseIP("192.168.1.60"), q1)
	if rc, _ := PacketRCode(rBlocked); rc != RCodeRefused {
		t.Fatalf("при взведённом kill-switch внешнее имя должно получать REFUSED, получено %d", rc)
	}
	qLocal, _ := BuildQueryPacket(0x5001, "orc.local", QTypeA)
	rLocal := srv.HandlePacket(context.Background(), net.ParseIP("192.168.1.60"), qLocal)
	if rc, _ := PacketRCode(rLocal); rc != RCodeNoError {
		t.Fatalf("orc.local должен отвечать NOERROR даже при kill-switch, получено %d", rc)
	}
}

func TestStartDisabledAndNonFatalBindFailure(t *testing.T) {
	cfgDisabled := config.Default()
	cfgDisabled.DNS.Enabled = false
	srvOff := NewServer(cfgDisabled, nil, nil, nil, nil)
	if err := srvOff.Start(context.Background()); err != nil {
		t.Fatalf("при dns.enabled=false Start не должен возвращать ошибку: %v", err)
	}
	if srvOff.StatusSnapshot().State != "disabled" {
		t.Fatalf("ожидался state=disabled, получено %+v", srvOff.StatusSnapshot())
	}

	cfgEnabled := config.Default()
	cfgEnabled.DNS.Enabled = true
	srvFail := NewServer(cfgEnabled, nil, nil, nil, &Options{
		ListenUDP: func(_ string) (net.PacketConn, error) {
			return nil, errors.New("address already in use")
		},
	})
	err := srvFail.Start(context.Background())
	if err == nil {
		t.Fatal("ожидалась ошибка привязки занятого порта")
	}
	snap := srvFail.StatusSnapshot()
	if snap.State != "error" || snap.LastError == "" {
		t.Fatalf("ошибка привязки должна отражаться в StatusSnapshot: %+v", snap)
	}
	srvFail.Stop()
}
