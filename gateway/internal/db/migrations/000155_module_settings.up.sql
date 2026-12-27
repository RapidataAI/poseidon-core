-- What people saved in Settings › Modules: value is the text the setting's variable would hold.
CREATE TABLE IF NOT EXISTS module_settings (
  module_id  text        NOT NULL,
  key        text        NOT NULL,
  value      text        NOT NULL,
  updated_by uuid        REFERENCES users (id) ON DELETE SET NULL,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (module_id, key)
);
