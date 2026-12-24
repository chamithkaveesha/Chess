-- The computer's accounts, one per level. The ids are also in internal/bot.
INSERT INTO users (id, name) VALUES
    ('00000000-0000-4000-8000-00000000b001', 'Computer (easy)'),
    ('00000000-0000-4000-8000-00000000b002', 'Computer (medium)'),
    ('00000000-0000-4000-8000-00000000b003', 'Computer (hard)');

-- Games against the computer do not change ratings.
ALTER TABLE games ADD COLUMN rated boolean NOT NULL DEFAULT true;
