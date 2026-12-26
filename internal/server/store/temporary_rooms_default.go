package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// temporaryRoomsVoiceMigration is the migration that runs
// pinTemporaryRoomsWithVoice.
const temporaryRoomsVoiceMigration = 92

// pinTemporaryRoomsWithVoice runs in migration 92 (issue #3230). The new
// create_temporary_rooms permission requires use_voice and defaults on for
// operators. A default is only the value of a cell with no stored row, so on
// a server whose owner had already turned a role's use_voice off, the new
// cell would read on while voice is off. Nobody would hold it (Requires
// withholds it), but every later permissions document would fail the
// dependency check ("create_temporary_rooms needs use_voice, which is off"),
// so the owner could change no permission without also knowing to turn the
// new cell off.
//
// So where a role's use_voice is stored off, its create_temporary_rooms is
// stored off too. A cell an owner already set keeps its value, and a role
// whose voice is on (or not stored) is left alone. What anyone holds is the
// same before and after, so, as with migration 44, the revision does not
// move and no audit row is written.
//
// The permission's name is written out, not read from the schema: a
// migration keeps the meaning it had when it shipped, and storing a cell is
// not a check of it (TestEveryPermissionIsChecked keeps the permission in
// notYetGated until #3233 gates its route).
func pinTemporaryRoomsWithVoice(ctx context.Context, tx *sql.Tx) error {
	const temporaryRooms = "create_temporary_rooms"
	now := credentialNow().Truncate(time.Millisecond).UnixMilli()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO role_permissions (role, permission, granted, updated_at)
		 SELECT role, ?, 0, ? FROM role_permissions WHERE permission = ? AND granted = 0
		 ON CONFLICT (role, permission) DO NOTHING`,
		temporaryRooms, now, string(schema.PermUseVoice)); err != nil {
		return fmt.Errorf("pin %s off where %s is off: %w", temporaryRooms, schema.PermUseVoice, err)
	}
	return nil
}
