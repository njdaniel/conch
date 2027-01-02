package store

// dmFileSequenceMigration is migration 59 (#2023, from the security review of
// #2246). A DM file's id on the wire is its sequence number within its
// conversation, the way a DM message's id is since migration 58 (#2236). The
// table's own rowid stays private as the key attachments join on, so the gap
// between two of a pair's uploads counts only that pair's uploads and never
// samples the uploads of the whole server.
//
// Existing rows are numbered per conversation in upload order. A file is never
// deleted, so the next number (the largest plus one) is never reused. (Since
// migration 61 one may be, and dm_file_numbers keeps the number.) The attach
// trigger is replaced to keep the number fixed as well.
var dmFileSequenceMigration = []string{
	`ALTER TABLE dm_files ADD COLUMN sequence INTEGER NOT NULL DEFAULT 1
		CHECK (typeof(sequence) = 'integer' AND sequence > 0)`,
	`DROP TRIGGER dm_files_attach_once`,
	`WITH numbered AS (
		SELECT id, ROW_NUMBER() OVER (PARTITION BY conversation_id ORDER BY id) AS sequence
		FROM dm_files
	)
	UPDATE dm_files SET sequence = numbered.sequence FROM numbered WHERE dm_files.id = numbered.id`,
	`CREATE UNIQUE INDEX dm_files_by_sequence ON dm_files (conversation_id, sequence)`,
	// Only message_id changes, once, from NULL, to a message of the same
	// conversation by the uploader.
	`CREATE TRIGGER dm_files_attach_once BEFORE UPDATE ON dm_files
WHEN OLD.message_id IS NOT NULL OR NEW.message_id IS NULL
  OR NEW.id IS NOT OLD.id OR NEW.conversation_id IS NOT OLD.conversation_id
  OR NEW.sequence IS NOT OLD.sequence
  OR NEW.uploader_id IS NOT OLD.uploader_id OR NEW.filename IS NOT OLD.filename
  OR NEW.media_type IS NOT OLD.media_type OR NEW.size IS NOT OLD.size
  OR NEW.sha256 IS NOT OLD.sha256 OR NEW.created_at IS NOT OLD.created_at
  OR NOT EXISTS (SELECT 1 FROM direct_messages WHERE id = NEW.message_id
                 AND conversation_id = OLD.conversation_id AND author_id = OLD.uploader_id)
BEGIN SELECT RAISE(ABORT, 'a file attaches once, to its uploader''s message in its conversation'); END`,
}
