package store

// dmFileNumberMigration is the migration dm_file_numbers (issue #3951). A
// conversation keeps the largest number it ever gave a file, so that the
// number of an upload that expired (migration 61 deletes its row) is not given
// to the next one: a message that still waits to be sent may name it. An
// existing conversation starts at the largest number it still has. Nothing else
// in a conversation's row may change, as before, and this only goes up.
var dmFileNumberMigration = []string{
	`ALTER TABLE dm_conversations ADD COLUMN newest_file INTEGER NOT NULL DEFAULT 0
		CHECK (typeof(newest_file) = 'integer' AND newest_file >= 0)`,
	`DROP TRIGGER dm_conversations_no_update`,
	`UPDATE dm_conversations SET newest_file =
		(SELECT COALESCE(MAX(sequence), 0) FROM dm_files WHERE conversation_id = dm_conversations.id)`,
	`CREATE TRIGGER dm_conversations_no_update BEFORE UPDATE ON dm_conversations
WHEN NEW.id IS NOT OLD.id OR NEW.lo IS NOT OLD.lo OR NEW.hi IS NOT OLD.hi
  OR NEW.created_at IS NOT OLD.created_at OR NEW.newest_file <= OLD.newest_file
BEGIN SELECT RAISE(ABORT, 'a conversation never changes, but for its file numbers, which only go up'); END`,
}
