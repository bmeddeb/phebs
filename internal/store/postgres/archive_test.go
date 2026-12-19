package postgres

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func TestPostgresArchiveFrames(t *testing.T) {
	src := BackupSource{SchemaVersion: len(migrations), Installation: "d4646ba8-b5ad-4ad5-a4b1-2a329691c14a", Epoch: 2}
	var b bytes.Buffer
	b.WriteString(archiveHeader(src))
	var first int
	for _, table := range archiveTables {
		b.WriteString(table + "\n")
		if table == "auth_setup" {
			first = b.Len()
			b.Write([]byte{0, 0, 0, 1, 0, 0, 0, 11, 0, 2, 0, 0, 0, 1, 1, 255, 255, 255, 255})
		}
		b.Write(make([]byte, 8))
	}
	raw := b.Bytes()
	check := func(data []byte) error { return VerifyArchive(t.Context(), bytes.NewReader(data), src) }
	if err := check(raw); err != nil {
		t.Fatal(err)
	}
	mutate := func(offset int, value uint32) []byte {
		data := bytes.Clone(raw)
		binary.BigEndian.PutUint32(data[first+offset:], value)
		return data
	}
	for name, data := range map[string][]byte{
		"trailing": append(bytes.Clone(raw), 0),
		"short":    raw[:len(raw)-1],
		"table":    bytes.Replace(raw, []byte("auth_user"), []byte("auth_user;"), 1),
		"epoch":    bytes.Replace(raw, []byte(" 2\n"), []byte(" 3\n"), 1),
		"rows":     mutate(0, archiveRows+1),
		"size":     mutate(4, archiveMaxRow+1),
		"field":    mutate(10, 12),
		"null":     mutate(15, 0xfffffffe),
	} {
		if err := check(data); !errors.Is(err, errArchive) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
