CREATE TABLE users (
    id          bigint PRIMARY KEY,
    age         integer,
    email       text,
    name        varchar(50),
    bio         text,
    created_at  timestamptz
);

CREATE TABLE orders (
    id          bigint PRIMARY KEY,
    user_id     bigint REFERENCES users(id),
    total_cents bigint,
    created_at  timestamptz
);
