package store

import (
	"errors"
	"time"
)

var ErrAIBudget = errors.New("超过每日或单任务预算，已拦截模型请求")

type AICharge struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
	Micros int64 `json:"micros"`
}

// The check and insert must be one SQLite write, including across DB handles.
// An interrupted process leaves a conservative reservation, never fresh credit.
func (d *DB) ReserveAI(task, model, fallback string, estimate AICharge, daily, perTask int64) (int64, error) {
	day := time.Now().Format(time.DateOnly)
	result, err := d.sql.Exec(`INSERT INTO ai_usage(day,task,model,fallback,state,input,output,micros)
 SELECT ?,?,?,?,'reserved',?,?,?
 WHERE (SELECT COALESCE(SUM(micros),0) FROM ai_usage WHERE day=?) <= ?
 AND (SELECT COALESCE(SUM(micros),0) FROM ai_usage WHERE task=?) <= ?`,
		day, task, model, fallback, estimate.Input, estimate.Output, estimate.Micros, day, daily-estimate.Micros, task, perTask-estimate.Micros)
	if err != nil {
		return 0, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return 0, err
	} else if n != 1 {
		return 0, ErrAIBudget
	}
	return result.LastInsertId()
}

// Settle once with the original price, even if reported usage exceeds the hold.
func (d *DB) SettleAI(id int64, state string, actual AICharge) error {
	result, err := d.sql.Exec(`UPDATE ai_usage SET state=?,input=?,output=?,micros=?
 WHERE id=? AND state='reserved' AND ? != 'reserved'`, state, actual.Input, actual.Output, actual.Micros, id, state)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("模型用量预留不存在或已结算")
	}
	return nil
}

type AIUsage struct {
	Day          string   `json:"day"`
	Task         string   `json:"task"`
	Measured     AICharge `json:"measured"`
	Estimated    AICharge `json:"estimated"`
	Reserved     AICharge `json:"reserved"`
	LastModel    string   `json:"lastModel"`
	LastFallback string   `json:"lastFallback"`
}

// First row is today's total. Each task row spans its full lifetime.
func (d *DB) AIUsage() ([]AIUsage, error) {
	day := time.Now().Format(time.DateOnly)
	rows, err := d.sql.Query(`WITH totals AS (
 SELECT '' AS scope,state,sum(input) AS i,sum(output) AS o,sum(micros) AS m,max(id) AS latest
 FROM ai_usage WHERE day=? GROUP BY state
 UNION ALL
 SELECT task,state,sum(input),sum(output),sum(micros),max(id) FROM ai_usage GROUP BY task,state)
 SELECT scope,t.state,i,o,m,u.model,u.fallback FROM totals t JOIN ai_usage u ON u.id=t.latest ORDER BY latest DESC`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []AIUsage{{Day: day}}
	indices := map[string]int{"": 0}
	for rows.Next() {
		var task, state, model, fallback string
		var c AICharge
		if err := rows.Scan(&task, &state, &c.Input, &c.Output, &c.Micros, &model, &fallback); err != nil {
			return nil, err
		}
		idx, ok := indices[task]
		if !ok {
			idx = len(list)
			indices[task] = idx
			list = append(list, AIUsage{Task: task, LastModel: model, LastFallback: fallback})
		}
		switch state {
		case "measured":
			list[idx].Measured = c
		case "estimated":
			list[idx].Estimated = c
		case "reserved":
			list[idx].Reserved = c
		}
	}
	return list, rows.Err()
}
