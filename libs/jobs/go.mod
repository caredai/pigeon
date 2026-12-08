module github.com/caredai/pigeon/libs/jobs

go 1.27

require (
	github.com/caredai/pigeon/libs/core v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/dockertest v0.0.0-00010101000000-000000000000
	github.com/jackc/pgx/v5 v5.13.0
	github.com/riverqueue/river v0.51.2
	github.com/riverqueue/river/riverdriver/riverpgxv5 v0.51.2
	github.com/riverqueue/river/rivertype v0.51.2
)

require (
	github.com/caredai/pigeon/libs/computeplan v0.0.0-00010101000000-000000000000 // indirect
	github.com/caredai/pigeon/libs/pgident v0.0.0-00010101000000-000000000000 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/riverqueue/river/riverdriver v0.51.2 // indirect
	github.com/riverqueue/river/rivershared v0.51.2 // indirect
	github.com/tidwall/gjson v1.20.0 // indirect
	github.com/tidwall/match v1.2.0 // indirect
	github.com/tidwall/pretty v1.2.1 // indirect
	github.com/tidwall/sjson v1.2.5 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/text v0.43.0 // indirect
)

replace (
	github.com/caredai/pigeon/libs/computeplan => ../computeplan
	github.com/caredai/pigeon/libs/core => ../core
	github.com/caredai/pigeon/libs/dockertest => ../dockertest
	github.com/caredai/pigeon/libs/pgident => ../pgident
)
