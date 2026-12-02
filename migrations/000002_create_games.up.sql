-- Finished games only. Live games are in Redis until they end.
CREATE TABLE games (
    id                  uuid        PRIMARY KEY,
    white_id            uuid        NOT NULL REFERENCES users (id),
    black_id            uuid        NOT NULL REFERENCES users (id),
    time_control        text        NOT NULL,                 -- e.g. '5+0'
    result              text        NOT NULL CHECK (result IN ('1-0', '0-1', '1/2-1/2')),
    reason              text        NOT NULL,                 -- checkmate, resign, timeout, stalemate, ...
    white_rating_before integer     NOT NULL,
    white_rating_after  integer     NOT NULL,
    black_rating_before integer     NOT NULL,
    black_rating_after  integer     NOT NULL,
    pgn                 text        NOT NULL,
    started_at          timestamptz NOT NULL,
    ended_at            timestamptz NOT NULL
);

CREATE INDEX games_white_id_idx ON games (white_id, ended_at DESC);
CREATE INDEX games_black_id_idx ON games (black_id, ended_at DESC);
