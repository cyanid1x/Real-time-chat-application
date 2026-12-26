-- +goose Up
ALTER TABLE conversations ADD COLUMN last_seq BIGINT NOT NULL DEFAULT 0;

ALTER TABLE messages ADD COLUMN seq BIGINT;
ALTER TABLE messages ADD COLUMN client_msg_id UUID;

-- number the messages you already have
UPDATE messages m SET seq = n.seq
FROM (SELECT id, row_number() OVER (PARTITION BY conversation_id ORDER BY id) AS seq
      FROM messages) n
WHERE m.id = n.id;

UPDATE conversations c SET last_seq =
    COALESCE((SELECT max(seq) FROM messages WHERE conversation_id = c.id), 0);

ALTER TABLE messages ALTER COLUMN seq SET NOT NULL;
ALTER TABLE messages ADD UNIQUE (conversation_id, seq);
ALTER TABLE messages ADD UNIQUE (conversation_id, sender_id, client_msg_id);

ALTER TABLE conversation_members
    ADD COLUMN last_delivered_seq BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN last_read_seq BIGINT NOT NULL DEFAULT 0;

CREATE INDEX conversation_members_user_idx ON conversation_members (user_id);

-- +goose Down
DROP INDEX conversation_members_user_idx;
ALTER TABLE conversation_members DROP COLUMN last_delivered_seq, DROP COLUMN last_read_seq;
ALTER TABLE messages DROP COLUMN seq, DROP COLUMN client_msg_id;
ALTER TABLE conversations DROP COLUMN last_seq;
