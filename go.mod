module github.com/kalandramo/lantai

go 1.27.1

require (
	github.com/jackc/pgx/v5 v5.10.0
	github.com/kalandramo/bald/pkg v0.18.0 // 固定到明确 tag，不跟踪 main；bald 是多模块仓库
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/rogpeppe/go-internal v1.14.1 // indirect
	golang.org/x/text v0.42.0 // indirect
)
