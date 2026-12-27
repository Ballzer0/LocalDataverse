ALTER TABLE principals ADD COLUMN ui_language_id integer NOT NULL DEFAULT 1033 CHECK (ui_language_id > 0);
