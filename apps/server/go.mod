module github.com/caredai/pigeon/apps/server

go 1.27

require (
	github.com/caredai/pigeon/libs/control v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/core v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/crypto v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/neon v0.0.0-00010101000000-000000000000
	github.com/caredai/pigeon/libs/pgident v0.0.0-00010101000000-000000000000
	github.com/spf13/cobra v1.10.2
)

require (
	github.com/caredai/pigeon/libs/computeplan v0.0.0-00010101000000-000000000000 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/spf13/pflag v1.0.9 // indirect
)

replace (
	github.com/caredai/pigeon/libs/computeplan => ../../libs/computeplan
	github.com/caredai/pigeon/libs/control => ../../libs/control
	github.com/caredai/pigeon/libs/core => ../../libs/core
	github.com/caredai/pigeon/libs/crypto => ../../libs/crypto
	github.com/caredai/pigeon/libs/neon => ../../libs/neon
	github.com/caredai/pigeon/libs/pgident => ../../libs/pgident
)
