package dbcomponent

import (
	"database/sql"
	"database/sql/driver"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

const Protocol = 1

type Config struct {
	Protocol                                       int
	Path, Address, Token, Database, User, Password string
}

type Request struct {
	Action, SQL string
	Args        []driver.Value
}

type Response struct {
	Error          string
	Columns, Types []string
	Rows           [][]driver.Value
	Done           bool
}

func init() { gob.Register(time.Time{}) }

// Serve runs the read-only database protocol over the parent process pipes.
func Serve(input io.Reader, output io.Writer, open func(Config) (*sql.DB, error)) error {
	dec, enc := gob.NewDecoder(input), gob.NewEncoder(output)
	var config Config
	if err := dec.Decode(&config); err != nil {
		return err
	}
	if config.Protocol != Protocol {
		return errors.New("database component protocol mismatch")
	}
	db, err := open(config)
	if err != nil {
		return enc.Encode(Response{Error: err.Error()})
	}
	defer db.Close()
	if err := enc.Encode(Response{}); err != nil {
		return err
	}
	var rows *sql.Rows
	closeRows := func() {
		if rows != nil {
			_ = rows.Close()
			rows = nil
		}
	}
	defer closeRows()
	for {
		var req Request
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var reply Response
		var requestErr error
		switch req.Action {
		case "query":
			closeRows()
			args := make([]any, len(req.Args))
			for i, arg := range req.Args {
				args[i] = arg
			}
			rows, requestErr = db.Query(req.SQL, args...)
			if requestErr == nil {
				var columns []*sql.ColumnType
				columns, requestErr = rows.ColumnTypes()
				for _, col := range columns {
					reply.Columns = append(reply.Columns, col.Name())
					reply.Types = append(reply.Types, col.DatabaseTypeName())
				}
			}
		case "next":
			if rows == nil {
				reply.Done = true
				break
			}
			reply, requestErr = fetchRows(rows)
			if reply.Done {
				closeRows()
			}
		case "close":
			closeRows()
		default:
			requestErr = errors.New("unsupported database component operation")
		}
		if requestErr != nil {
			closeRows()
			reply.Error = requestErr.Error()
		}
		if err := enc.Encode(reply); err != nil {
			return err
		}
	}
}

func fetchRows(rows *sql.Rows) (Response, error) {
	columns, err := rows.Columns()
	if err != nil {
		return Response{}, err
	}
	var reply Response
	bytes := 0
	for len(reply.Rows) < 32 && bytes < 256<<10 {
		if !rows.Next() {
			reply.Done = true
			return reply, rows.Err()
		}
		values, targets := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return reply, err
		}
		result := make([]driver.Value, len(values))
		for i, value := range values {
			converted, err := driver.DefaultParameterConverter.ConvertValue(value)
			if err != nil {
				if s, ok := value.(fmt.Stringer); ok {
					converted = s.String()
				} else if raw, err := json.Marshal(value); err == nil {
					converted = string(raw)
				} else {
					converted = fmt.Sprint(value)
				}
			}
			switch v := converted.(type) {
			case string:
				bytes += len(v)
			case []byte:
				bytes += len(v)
			}
			if bytes > 32<<20 {
				return reply, errors.New("database component row exceeds transfer limit")
			}
			result[i] = converted
		}
		reply.Rows = append(reply.Rows, result)
	}
	return reply, nil
}
