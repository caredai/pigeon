module github.com/caredai/pigeon/libs/neon

go 1.27

require (
	github.com/caredai/pigeon/libs/core v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/pgident v0.0.0-00010101000000-000000000000
)

require github.com/caredai/pigeon/libs/computeplan v0.0.0-00010101000000-000000000000 // indirect

replace (
	github.com/caredai/pigeon/libs/computeplan => ../computeplan
	github.com/caredai/pigeon/libs/core => ../core
	github.com/caredai/pigeon/libs/pgident => ../pgident
)
