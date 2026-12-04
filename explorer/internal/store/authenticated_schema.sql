-- Explicit development backend only. Never applied by Store.Open or by the
-- existing recovery backend; initialization refuses existing derived state.
CREATE TABLE constella_auth_nodes (
    location BYTEA PRIMARY KEY CHECK(octet_length(location)=34),
    record BYTEA NOT NULL CHECK(octet_length(record) IN (32,132))
);
CREATE TABLE constella_auth_accounts (
    addr BYTEA PRIMARY KEY REFERENCES accounts(addr) ON DELETE CASCADE CHECK(octet_length(addr)=32),
    checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32)
);
CREATE TABLE constella_auth_context (
    height BIGINT PRIMARY KEY CHECK(height BETWEEN 1 AND 4294967295),
    raw BYTEA NOT NULL CHECK(octet_length(raw) BETWEEN 128 AND 4096)
);
CREATE TABLE constella_auth_undo (
    tip BYTEA PRIMARY KEY CHECK(octet_length(tip)=32),
    record BYTEA NOT NULL CHECK(octet_length(record) BETWEEN 1 AND 1048576),
    checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32)
);
CREATE TABLE constella_auth_checkpoint (
    id BOOLEAN PRIMARY KEY CHECK(id),
    record BYTEA NOT NULL CHECK(octet_length(record) BETWEEN 1 AND 8192),
    checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32)
);
CREATE TABLE constella_auth_counts (
    id BOOLEAN PRIMARY KEY CHECK(id),
    accounts BIGINT NOT NULL CHECK(accounts>=0),
    checksums BIGINT NOT NULL CHECK(checksums>=0),
    nodes BIGINT NOT NULL CHECK(nodes>=0),
    contexts BIGINT NOT NULL CHECK(contexts>=0),
    undos BIGINT NOT NULL CHECK(undos>=0)
);
INSERT INTO constella_auth_counts VALUES(true,0,0,0,0,0);

-- Transition tables count only changed rows, never scan all historical/current
-- rows at startup. Trigger arguments are fixed literals in the initializer.
CREATE FUNCTION constella_auth_count_rows() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE delta BIGINT;
BEGIN
    SELECT count(*) INTO delta FROM auth_changed;
    IF TG_OP='DELETE' THEN delta := -delta; END IF;
    IF delta<>0 THEN
        EXECUTE format('UPDATE constella_auth_counts SET %I=%I+$1 WHERE id=true',TG_ARGV[0],TG_ARGV[0]) USING delta;
    END IF;
    RETURN NULL;
END $$;

CREATE FUNCTION constella_auth_require_writer() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_setting('constella.auth_writer',true) IS DISTINCT FROM '1' THEN
        RAISE EXCEPTION 'authenticated state requires its transactional writer';
    END IF;
    RETURN NULL;
END $$;
