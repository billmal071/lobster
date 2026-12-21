package store

import (
	"database/sql"
	"errors"
	"fmt"
)

var keyLegacyDestination = DestinationKey

func backfillDestinationKeys(db *sql.DB) (unkeyed, err error) {
	rows, err := db.Query(`SELECT id, output_path FROM downloads WHERE output_key = ''`)
	if err != nil {
		return nil, err
	}
	type row struct {
		id   int
		path string
	}
	var pending []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.path); err != nil {
			rows.Close()
			return nil, err
		}
		pending = append(pending, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	type failure struct {
		row
		err error
	}
	var failed []failure
	for _, r := range pending {
		key, keyErr := keyLegacyDestination(r.path)
		if keyErr != nil {
			if !errors.Is(keyErr, ErrNoDestination) {
				failed = append(failed, failure{r, keyErr})
			}
			continue
		}
		if _, err := db.Exec(`UPDATE downloads SET output_key = ? WHERE id = ? AND output_key = ''`, key, r.id); err != nil {
			return nil, err
		}
	}
	for _, f := range failed {
		unfinished, err := stillUnfinished(db, f.id)
		if err != nil {
			return nil, err
		}
		if unfinished {
			return fmt.Errorf("cannot check download #%d's output path %s; fix its access or remove the download: %w", f.id, f.path, f.err), nil
		}
	}
	return nil, nil
}

func stillUnfinished(db *sql.DB, id int) (bool, error) {
	var status string
	err := db.QueryRow(`SELECT status FROM downloads WHERE id = ?`, id).Scan(&status)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status != "completed", nil
}
