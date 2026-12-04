package doctrinetransport

import (
	"errors"
	"fmt"
	"testing"
)

// The texts are those of go-sql-driver/mysql's MySQLError.Error(), "Error
// %d (%s): %s" (or "Error %d: %s" without SQL state), as MySQL 8 and
// MariaDB 11 send them; database/mysqltest checks them against a server.
func TestLockConflictRecognizesOnlyMySQLLockErrors(t *testing.T) {
	for text, want := range map[string]bool{
		"Error 1213 (40001): Deadlock found when trying to get lock; try restarting transaction": true,
		"Error 1205 (HY000): Lock wait timeout exceeded; try restarting transaction":             true,
		"Error 1213: Deadlock found when trying to get lock; try restarting transaction":         true,
		"Error 1205: Lock wait timeout exceeded; try restarting transaction":                     true,

		"Error 1062 (23000): Duplicate entry '1' for key 'messenger_messages.PRIMARY'": false,
		"Error 1146 (42S02): Table 'app.messenger_messages' doesn't exist":             false,
		"Error 12130 (HY000): some other error":                                        false,
		"Error 12050: some other error":                                                false,
		"Error 11213 (HY000): some other error":                                        false,
		"invalid connection":                                                           false,
		"driver: bad connection":                                                       false,
		"context deadline exceeded":                                                    false,
		"pq: deadlock detected":                                                        false,
	} {
		for _, err := range []error{errors.New(text), fmt.Errorf("database: query failed: %w", errors.New(text))} {
			if got := lockConflict(err); got != want {
				t.Errorf("lockConflict(%q) = %v, want %v", err, got, want)
			}
		}
	}
}

// The claim of a MySQL worker that loses a lock race is attempted again, up
// to three times, and then gives up as an empty poll: the next poll will do.
// Any other error is returned at once.
func TestClaimRetriesLockConflictsThenGivesUpAsAnEmptyPoll(t *testing.T) {
	deadlock := fmt.Errorf("database: %w", errors.New("Error 1213 (40001): Deadlock found when trying to get lock; try restarting transaction"))
	timeout := errors.New("Error 1205 (HY000): Lock wait timeout exceeded; try restarting transaction")
	other := errors.New("Error 1146 (42S02): Table 'app.messenger_messages' doesn't exist")
	tests := []struct {
		name         string
		results      []error
		wantAttempts int
		wantGaveUp   bool
		wantErr      error
	}{
		{"success", []error{nil}, 1, false, nil},
		{"a lost race, then success", []error{deadlock, nil}, 2, false, nil},
		{"two lost races, then success", []error{timeout, deadlock, nil}, 3, false, nil},
		{"three lost races: an empty poll", []error{deadlock, timeout, deadlock, nil}, 3, true, nil},
		{"another error", []error{other, nil}, 1, false, other},
		{"a lost race, then another error", []error{deadlock, other, nil}, 2, false, other},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempts := 0
			gaveUp, err := retryLockConflicts(func() error {
				attempts++
				return tt.results[attempts-1]
			})
			if attempts != tt.wantAttempts || gaveUp != tt.wantGaveUp || !errors.Is(err, tt.wantErr) || (tt.wantErr == nil) != (err == nil) {
				t.Errorf("attempts=%d gaveUp=%v err=%v, want %d, %v, %v", attempts, gaveUp, err, tt.wantAttempts, tt.wantGaveUp, tt.wantErr)
			}
		})
	}
}
