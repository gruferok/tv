// Package dns реализует лёгкий встроенный DNS-сервер orc (RFC 1035, UDP и TCP)
// для локальных имён (orc.local), фильтрации рекламных доменов и кэширования
// ответов для ТВ с ограничением доступа по dns.allowCidr (docs/06 §9, docs/09 §6.4).
package dns

import (
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"time"
)

const (
	headerLen = 12

	flagQR = 1 << 15
	flagAA = 1 << 10
	flagTC = 1 << 9
	flagRD = 1 << 8
	flagRA = 1 << 7

	// Коды ответа RCODE (RFC 1035 §4.1.1).
	RCodeNoError  uint8 = 0
	RCodeFormErr  uint8 = 1
	RCodeServFail uint8 = 2
	RCodeNXDomain uint8 = 3
	RCodeNotImpl  uint8 = 4
	RCodeRefused  uint8 = 5

	// Типы записей QTYPE.
	QTypeA     uint16 = 1
	QTypeCNAME uint16 = 5
	QTypePTR   uint16 = 12
	QTypeTXT   uint16 = 16
	QTypeAAAA  uint16 = 28
	QTypeHTTPS uint16 = 65

	QClassIN uint16 = 1
)

// ErrMalformedPacket сигнализирует о некорректном DNS-пакете.
var ErrMalformedPacket = errors.New("некорректный DNS-пакет")

// ParsedQuery содержит разобранный заголовок и первый вопрос DNS-запроса.
type ParsedQuery struct {
	ID          uint16
	Flags       uint16
	Opcode      uint8
	Name        string
	QType       uint16
	QClass      uint16
	QuestionEnd int
}

// ARecord — IPv4-ответ для синтезируемых локальных записей (orc.local).
type ARecord struct {
	IPv4 [4]byte
	TTL  uint32
}

// ParseQuery разбирает входящий DNS-запрос с защитой от выхода за границы и циклов сжатия.
func ParseQuery(pkt []byte) (ParsedQuery, error) {
	if len(pkt) < headerLen {
		return ParsedQuery{}, ErrMalformedPacket
	}
	id := binary.BigEndian.Uint16(pkt[0:2])
	flags := binary.BigEndian.Uint16(pkt[2:4])
	if flags&flagQR != 0 {
		return ParsedQuery{}, ErrMalformedPacket
	}
	qdCount := binary.BigEndian.Uint16(pkt[4:6])
	if qdCount == 0 {
		return ParsedQuery{
			ID:          id,
			Flags:       flags,
			Opcode:      uint8((flags >> 11) & 0x0F),
			QuestionEnd: headerLen,
		}, ErrMalformedPacket
	}
	name, nextOff, err := readDomainName(pkt, headerLen)
	if err != nil || nextOff+4 > len(pkt) {
		return ParsedQuery{}, ErrMalformedPacket
	}
	qtype := binary.BigEndian.Uint16(pkt[nextOff : nextOff+2])
	qclass := binary.BigEndian.Uint16(pkt[nextOff+2 : nextOff+4])
	return ParsedQuery{
		ID:          id,
		Flags:       flags,
		Opcode:      uint8((flags >> 11) & 0x0F),
		Name:        strings.TrimSuffix(name, "."),
		QType:       qtype,
		QClass:      qclass,
		QuestionEnd: nextOff + 4,
	}, nil
}

// BuildResponse собирает DNS-ответ на исходный запрос (с сохранением секции Question).
func BuildResponse(rawQuery []byte, q ParsedQuery, rcode uint8, authoritative bool, answers []ARecord) []byte {
	qEnd := q.QuestionEnd
	hasQuestion := qEnd > headerLen && qEnd <= len(rawQuery)
	qdCount := uint16(0)
	qSectionLen := 0
	if hasQuestion {
		qdCount = 1
		qSectionLen = qEnd - headerLen
	}

	flags := uint16(flagQR | flagRA | uint16(rcode&0x0F))
	if q.Flags&flagRD != 0 {
		flags |= flagRD
	}
	if authoritative {
		flags |= flagAA
	}

	anCount := uint16(0)
	if hasQuestion && rcode == RCodeNoError {
		anCount = uint16(len(answers))
	}

	out := make([]byte, headerLen+qSectionLen+int(anCount)*16)
	binary.BigEndian.PutUint16(out[0:2], q.ID)
	binary.BigEndian.PutUint16(out[2:4], flags)
	binary.BigEndian.PutUint16(out[4:6], qdCount)
	binary.BigEndian.PutUint16(out[6:8], anCount)
	binary.BigEndian.PutUint16(out[8:10], 0)
	binary.BigEndian.PutUint16(out[10:12], 0)

	pos := headerLen
	if hasQuestion {
		copy(out[pos:pos+qSectionLen], rawQuery[headerLen:qEnd])
		pos += qSectionLen
	}

	for i := 0; i < int(anCount); i++ {
		ans := answers[i]
		// Сжатая ссылка 0xC00C на имя вопроса в смещении 12.
		out[pos] = 0xC0
		out[pos+1] = 0x0C
		binary.BigEndian.PutUint16(out[pos+2:pos+4], QTypeA)
		binary.BigEndian.PutUint16(out[pos+4:pos+6], QClassIN)
		binary.BigEndian.PutUint32(out[pos+6:pos+10], ans.TTL)
		binary.BigEndian.PutUint16(out[pos+10:pos+12], 4)
		copy(out[pos+12:pos+16], ans.IPv4[:])
		pos += 16
	}
	return out
}

// BuildQueryPacket кодирует стандартный рекурсивный DNS-запрос (для тестов и локальных проверок).
func BuildQueryPacket(id uint16, domain string, qtype uint16) ([]byte, error) {
	clean := strings.TrimSuffix(strings.TrimSpace(domain), ".")
	if clean == "" || len(clean) > 253 {
		return nil, ErrMalformedPacket
	}
	labels := strings.Split(clean, ".")
	qname := make([]byte, 0, len(clean)+2)
	for _, lb := range labels {
		if lb == "" || len(lb) > 63 {
			return nil, ErrMalformedPacket
		}
		qname = append(qname, byte(len(lb)))
		qname = append(qname, lb...)
	}
	qname = append(qname, 0)

	pkt := make([]byte, headerLen+len(qname)+4)
	binary.BigEndian.PutUint16(pkt[0:2], id)
	binary.BigEndian.PutUint16(pkt[2:4], flagRD)
	binary.BigEndian.PutUint16(pkt[4:6], 1)
	copy(pkt[headerLen:headerLen+len(qname)], qname)
	pos := headerLen + len(qname)
	binary.BigEndian.PutUint16(pkt[pos:pos+2], qtype)
	binary.BigEndian.PutUint16(pkt[pos+2:pos+4], QClassIN)
	return pkt, nil
}

// RewriteTxID возвращает копию DNS-пакета с подставленным идентификатором транзакции.
func RewriteTxID(pkt []byte, id uint16) []byte {
	if len(pkt) < headerLen {
		return nil
	}
	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	binary.BigEndian.PutUint16(cp[0:2], id)
	return cp
}

// PacketRCode извлекает код ответа RCODE из готового DNS-пакета.
func PacketRCode(pkt []byte) (uint8, bool) {
	if len(pkt) < headerLen {
		return 0, false
	}
	flags := binary.BigEndian.Uint16(pkt[2:4])
	return uint8(flags & 0x0F), true
}

// IsTruncated проверяет флаг TC=1 в заголовке ответа.
func IsTruncated(pkt []byte) bool {
	if len(pkt) < headerLen {
		return false
	}
	return binary.BigEndian.Uint16(pkt[2:4])&flagTC != 0
}

// ExtractFirstIPv4 читает первый IPv4 A-ответ из DNS-ответа (удобно для проверок и журнала).
func ExtractFirstIPv4(pkt []byte) string {
	if len(pkt) < headerLen {
		return ""
	}
	qd := int(binary.BigEndian.Uint16(pkt[4:6]))
	an := int(binary.BigEndian.Uint16(pkt[6:8]))
	off := headerLen
	for i := 0; i < qd; i++ {
		_, next, err := readDomainName(pkt, off)
		if err != nil || next+4 > len(pkt) {
			return ""
		}
		off = next + 4
	}
	for i := 0; i < an; i++ {
		_, next, err := readDomainName(pkt, off)
		if err != nil || next+10 > len(pkt) {
			return ""
		}
		rtype := binary.BigEndian.Uint16(pkt[next : next+2])
		rdlen := int(binary.BigEndian.Uint16(pkt[next+8 : next+10]))
		rdataOff := next + 10
		if rdataOff+rdlen > len(pkt) {
			return ""
		}
		if rtype == QTypeA && rdlen == 4 {
			return net.IPv4(pkt[rdataOff], pkt[rdataOff+1], pkt[rdataOff+2], pkt[rdataOff+3]).String()
		}
		off = rdataOff + rdlen
	}
	return ""
}

// ExtractCacheTTL вычисляет TTL для кэша из ответа апстрима в границах [minSec, maxSec].
func ExtractCacheTTL(pkt []byte, defaultSec int) time.Duration {
	if defaultSec <= 0 {
		return 0
	}
	maxSec := defaultSec
	minSec := 30
	if minSec > maxSec {
		minSec = maxSec
	}
	if len(pkt) < headerLen {
		return time.Duration(defaultSec) * time.Second
	}
	qd := int(binary.BigEndian.Uint16(pkt[4:6]))
	an := int(binary.BigEndian.Uint16(pkt[6:8]))
	off := headerLen
	for i := 0; i < qd; i++ {
		_, next, err := readDomainName(pkt, off)
		if err != nil || next+4 > len(pkt) {
			return time.Duration(defaultSec) * time.Second
		}
		off = next + 4
	}
	found := false
	minTTL := uint32(maxSec)
	for i := 0; i < an; i++ {
		_, next, err := readDomainName(pkt, off)
		if err != nil || next+10 > len(pkt) {
			break
		}
		ttl := binary.BigEndian.Uint32(pkt[next+4 : next+8])
		rdlen := int(binary.BigEndian.Uint16(pkt[next+8 : next+10]))
		if next+10+rdlen > len(pkt) {
			break
		}
		if !found || ttl < minTTL {
			minTTL = ttl
			found = true
		}
		off = next + 10 + rdlen
	}
	if !found {
		return time.Duration(minSec) * time.Second
	}
	sec := int(minTTL)
	if sec < minSec {
		sec = minSec
	}
	if sec > maxSec {
		sec = maxSec
	}
	return time.Duration(sec) * time.Second
}

func readDomainName(pkt []byte, start int) (string, int, error) {
	if start < 0 || start >= len(pkt) {
		return "", 0, ErrMalformedPacket
	}
	var labels []string
	off := start
	nextAfter := -1
	jumps := 0
	totalLen := 0

	for {
		if off >= len(pkt) {
			return "", 0, ErrMalformedPacket
		}
		b := pkt[off]
		if b == 0 {
			if nextAfter < 0 {
				nextAfter = off + 1
			}
			break
		}
		if b&0xC0 == 0xC0 {
			if off+1 >= len(pkt) {
				return "", 0, ErrMalformedPacket
			}
			jumps++
			if jumps > 64 {
				return "", 0, ErrMalformedPacket
			}
			if nextAfter < 0 {
				nextAfter = off + 2
			}
			ptr := int(b&0x3F)<<8 | int(pkt[off+1])
			if ptr >= len(pkt) {
				return "", 0, ErrMalformedPacket
			}
			off = ptr
			continue
		}
		if b&0xC0 != 0 {
			return "", 0, ErrMalformedPacket
		}
		lbLen := int(b)
		off++
		if off+lbLen > len(pkt) {
			return "", 0, ErrMalformedPacket
		}
		totalLen += lbLen + 1
		if totalLen > 255 {
			return "", 0, ErrMalformedPacket
		}
		labels = append(labels, string(pkt[off:off+lbLen]))
		off += lbLen
	}
	return strings.Join(labels, "."), nextAfter, nil
}
