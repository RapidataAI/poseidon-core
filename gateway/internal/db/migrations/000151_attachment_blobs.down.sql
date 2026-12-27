-- Rows whose bytes live only in the blob store cannot come back into data, so the downgrade refuses.
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM message_attachments WHERE data IS NULL) THEN
    RAISE EXCEPTION 'message_attachments rows keep their bytes only in the attachments blob store';
  END IF;
END $$;
ALTER TABLE message_attachments ALTER COLUMN data SET NOT NULL, DROP COLUMN size;
