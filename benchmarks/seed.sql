-- The data both applications read: the same SQLite file is copied into the
-- two images, so neither side has an easier dataset.
-- WAL is what Symfony Go enables on its SQLite connections; the mode is
-- stored in the file, so the PHP side reads it in WAL too.
PRAGMA journal_mode = WAL;

CREATE TABLE posts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    title VARCHAR(120) NOT NULL,
    slug VARCHAR(140) NOT NULL UNIQUE,
    body CLOB NOT NULL,
    published BOOLEAN NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL
);
CREATE INDEX posts_published_created_at ON posts (published, created_at);

WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 200)
INSERT INTO posts (title, slug, body, published, created_at)
SELECT
    'Post number ' || i || ' <with> "quotes" & ampersand',
    'post-' || i,
    'Body of post ' || i || '. Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor incididunt ut labore et dolore magna aliqua.',
    i % 4 != 0,
    datetime('2026-01-01 00:00:00', '+' || i || ' hours')
FROM n;
