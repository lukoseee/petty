-- Separate database for `make test` so tests never touch dev data.
CREATE DATABASE petty_test OWNER petty;
