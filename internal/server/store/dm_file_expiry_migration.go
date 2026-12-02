package store

// dmFileExpiryMigration is migration 61 (#2292). A DM file that was uploaded
// and never sent in a message (a pending upload) may now be deleted, so the
// expiry sweep can free its row and, with it, its bytes. A file a message
// carries is still never deleted: the trigger is replaced, not dropped, and
// refuses any row whose message_id is set.
var dmFileExpiryMigration = []string{
	`DROP TRIGGER dm_files_no_delete`,
	`CREATE TRIGGER dm_files_no_delete BEFORE DELETE ON dm_files
WHEN OLD.message_id IS NOT NULL
BEGIN SELECT RAISE(ABORT, 'a file a message carries is never deleted'); END`,
}
