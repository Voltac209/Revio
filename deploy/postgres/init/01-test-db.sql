-- Separate database for `go test`, so tests never touch dev data.
CREATE DATABASE revio_test OWNER revio;
