module github.com/caredai/pigeon/libs/metering

go 1.27

require (
	github.com/caredai/pigeon/libs/computeplan v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/control v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/core v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/pgident v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/proto v0.0.0-00010101000000-000000000000
	google.golang.org/protobuf v1.36.12
)

replace (
	github.com/caredai/pigeon/libs/computeplan => ../computeplan
	github.com/caredai/pigeon/libs/control => ../control
	github.com/caredai/pigeon/libs/core => ../core
	github.com/caredai/pigeon/libs/pgident => ../pgident
	github.com/caredai/pigeon/libs/proto => ../proto
)
