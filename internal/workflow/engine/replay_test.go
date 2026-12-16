package engine

import (
	"errors"
	"testing"
)

func TestVerifyEventChain(t *testing.T) {
	rows := make([]eventChainRow, 2)
	rows[0] = eventChainRow{seq: 1, typ: "run.started", schemaVersion: 1, payload: []byte("{}"), prevHash: make([]byte, 32)}
	rows[0].hash = chainHash(rows[0].prevHash, rows[0].seq, rows[0].typ, rows[0].payload)
	rows[1] = eventChainRow{seq: 2, typ: "run.state_changed", schemaVersion: 1, payload: []byte("state=Running"), prevHash: rows[0].hash}
	rows[1].hash = chainHash(rows[1].prevHash, rows[1].seq, rows[1].typ, rows[1].payload)

	if err := verifyEventChain(rows); err != nil {
		t.Fatalf("valid chain rejected: %v", err)
	}

	mutations := map[string]func([]eventChainRow){
		"gap":           func(rows []eventChainRow) { rows[1].seq++ },
		"previous hash": func(rows []eventChainRow) { rows[1].prevHash[0] ^= 0xff },
		"payload":       func(rows []eventChainRow) { rows[1].payload[0] ^= 0xff },
		"event hash":    func(rows []eventChainRow) { rows[1].hash[0] ^= 0xff },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			copyRows := make([]eventChainRow, len(rows))
			for i := range rows {
				copyRows[i] = rows[i]
				copyRows[i].payload = append([]byte(nil), rows[i].payload...)
				copyRows[i].prevHash = append([]byte(nil), rows[i].prevHash...)
				copyRows[i].hash = append([]byte(nil), rows[i].hash...)
			}
			mutate(copyRows)
			if err := verifyEventChain(copyRows); !errors.Is(err, ErrInvalidEventChain) {
				t.Fatalf("verifyEventChain error = %v, want ErrInvalidEventChain", err)
			}
		})
	}
}
