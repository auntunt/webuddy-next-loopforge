-- Optional MySQL DDL before restart. Skip if incremental migration already added the column.
ALTER TABLE collab_entries ADD COLUMN meta_json LONGTEXT;
