// Package dbsocket carries the panel's database/sql operations over a local
// socket. The database service authorizes every statement in SQLite.
package dbsocket

import (
	"database/sql/driver"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
)

const (
	maxRequest   = 1 << 20
	maxResponse  = 16 << 20
	queryTimeout = 30 * time.Second
)

type request struct {
	Op   string
	SQL  string     `json:",omitempty"`
	Args []argument `json:",omitempty"`
}

type argument struct {
	Name  string `json:",omitempty"`
	Value value
}

type response struct {
	Error    string    `json:",omitempty"`
	Columns  []string  `json:",omitempty"`
	Rows     [][]value `json:",omitempty"`
	Inserted int64     `json:",omitempty"`
	Affected int64     `json:",omitempty"`
}

type value struct {
	Kind   byte   `json:",omitempty"`
	Data   []byte `json:",omitempty"`
	Number int64  `json:",omitempty"`
}

func encodeValue(v any) (value, error) {
	switch v := v.(type) {
	case nil:
		return value{}, nil
	case int64:
		return value{Kind: 'i', Number: v}, nil
	case float64:
		return value{Kind: 'f', Number: int64(math.Float64bits(v))}, nil
	case bool:
		var number int64
		if v {
			number = 1
		}
		return value{Kind: 'i', Number: number}, nil
	case []byte:
		if v == nil {
			return value{}, nil
		}
		return value{Kind: 'b', Data: v}, nil
	case string:
		return value{Kind: 's', Data: []byte(v)}, nil
	case time.Time:
		data, err := v.MarshalText()
		return value{Kind: 't', Data: data}, err
	default:
		return value{}, fmt.Errorf("unsupported database value %T", v)
	}
}

func (v value) decode() (driver.Value, error) {
	switch v.Kind {
	case 0:
		return nil, nil
	case 'i':
		return v.Number, nil
	case 'f':
		return math.Float64frombits(uint64(v.Number)), nil
	case 'b':
		if v.Data == nil {
			return []byte{}, nil
		}
		return v.Data, nil
	case 's':
		return string(v.Data), nil
	case 't':
		return time.Parse(time.RFC3339Nano, string(v.Data))
	default:
		return nil, errors.New("invalid database value")
	}
}

func readFrame(in io.Reader, dst any, limit uint32) error {
	var size uint32
	if err := binary.Read(in, binary.BigEndian, &size); err != nil {
		return err
	}
	if size == 0 || size > limit {
		return errors.New("invalid database message size")
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(in, body); err != nil {
		return err
	}
	return json.Unmarshal(body, dst)
}

func writeFrame(out io.Writer, src any, limit int) error {
	body, err := json.Marshal(src)
	if err != nil {
		return err
	}
	if len(body) > limit {
		return errors.New("database message exceeds size limit")
	}
	if err := binary.Write(out, binary.BigEndian, uint32(len(body))); err != nil {
		return err
	}
	_, err = out.Write(body)
	return err
}
