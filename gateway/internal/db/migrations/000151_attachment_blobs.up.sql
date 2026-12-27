-- Attachment bytes move to the attachments blob store under the row's id; data holds only rows not yet moved.
ALTER TABLE message_attachments ALTER COLUMN data DROP NOT NULL, ADD COLUMN size bigint;
