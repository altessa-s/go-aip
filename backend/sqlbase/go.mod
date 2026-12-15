module github.com/altessa-s/go-aip/backend/sqlbase

go 1.27.0

toolchain go1.27.5

require (
	github.com/altessa-s/go-aip v0.3.1
	github.com/altessa-s/go-aip/backend/clickhouse v0.3.0
	github.com/altessa-s/go-aip/backend/mariadb v0.3.0
	github.com/altessa-s/go-aip/backend/postgres v0.3.0
	github.com/altessa-s/go-atlas-core v0.5.1
	github.com/altessa-s/go-atlas-core/types/decimal128 v0.5.1
	github.com/shopspring/decimal v1.6.0
	github.com/stretchr/testify v1.12.1
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261123191846-1e707ab9fbc2
	google.golang.org/protobuf v1.36.12
)

require (
	cel.dev/cel-go v0.33.4 // indirect
	cel.dev/expr v0.25.1 // indirect
	github.com/altessa-s/go-kryptos v0.2.1 // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/exp v0.0.0-20240823005443-9b4947da3948 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261123191846-1e707ab9fbc2 // indirect
)

replace (
	github.com/altessa-s/go-aip => ../..
	github.com/altessa-s/go-aip/backend/clickhouse => ../clickhouse
	github.com/altessa-s/go-aip/backend/mariadb => ../mariadb
	github.com/altessa-s/go-aip/backend/postgres => ../postgres
)
