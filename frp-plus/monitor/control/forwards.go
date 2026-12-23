package control

import (
	"context"
	"database/sql"
)

// Forwards returns the ports of every line that has some, in ascending order.
func (s *Store) Forwards(ctx context.Context) (map[string][]int, error) {
	result := map[string][]int{}
	err := s.call(ctx, func(tx *sql.Tx) error {
		rows, err := tx.Query("SELECT line,port FROM forwards ORDER BY line,port")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			var port int
			if err = rows.Scan(&line, &port); err != nil {
				return err
			}
			result[line] = append(result[line], port)
		}
		return rows.Err()
	})
	return result, err
}

// ChangeForwards puts ports on a line or takes them off it, all or none. A port
// that is already as wanted stays so.
func (s *Store) ChangeForwards(ctx context.Context, line string, ports []int, on bool) error {
	statement := "DELETE FROM forwards WHERE line=? AND port=?"
	if on {
		statement = "INSERT INTO forwards(line,port) VALUES(?,?) ON CONFLICT DO NOTHING"
	}
	return s.call(ctx, func(tx *sql.Tx) error {
		for _, port := range ports {
			if _, err := tx.Exec(statement, line, port); err != nil {
				return err
			}
		}
		return nil
	})
}
