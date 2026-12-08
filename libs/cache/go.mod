module github.com/caredai/pigeon/libs/cache

go 1.27

require (
	github.com/caredai/pigeon/libs/core v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/dockertest v0.0.0-00010101000000-000000000000
	github.com/jackc/pgx/v5 v5.13.0
	github.com/valkey-io/valkey-go v1.0.79
)

require (
	github.com/caredai/pigeon/libs/computeplan v0.0.0-00010101000000-000000000000 // indirect
	github.com/caredai/pigeon/libs/pgident v0.0.0-00010101000000-000000000000 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)

replace (
	github.com/caredai/pigeon/libs/computeplan => ../computeplan
	github.com/caredai/pigeon/libs/core => ../core
	github.com/caredai/pigeon/libs/dockertest => ../dockertest
	github.com/caredai/pigeon/libs/pgident => ../pgident
)
