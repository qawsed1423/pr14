CREATE TABLE IF NOT EXISTS notes (
  id BIGSERIAL PRIMARY KEY,
  title TEXT NOT NULL,
  content TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Частичный индекс для поиска по заголовку, если часто ищем по prefix
CREATE INDEX IF NOT EXISTS idx_notes_title_gin
ON notes USING GIN (to_tsvector('simple', title));

-- Индекс для keyset-пагинации
CREATE INDEX IF NOT EXISTS idx_notes_created_id ON notes (created_at, id);

CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
