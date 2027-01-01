module github.com/joaoprofile/gofi-sdk-go/msq/provider/redis

go 1.27.5

require (
	github.com/alicebob/miniredis/v2 v2.37.0
	github.com/google/uuid v1.6.0
	github.com/joaoprofile/gofi-sdk-go/msq v0.2.29
	github.com/joaoprofile/gofi-sdk-go/obs v0.2.29
	github.com/redis/go-redis/v9 v9.18.0
	github.com/stretchr/testify v1.12.1
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dgryski/go-rendezvous v0.0.0-20200823014737-9f7001d12a5f // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/joaoprofile/gofi-sdk-go/base v0.2.29 // indirect
	github.com/yuin/gopher-lua v1.1.1 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/otel v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
	go.uber.org/atomic v1.11.0 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
)

replace (
	github.com/joaoprofile/gofi-sdk-go/base => ../../../base
	github.com/joaoprofile/gofi-sdk-go/msq => ../..
	github.com/joaoprofile/gofi-sdk-go/obs => ../../../obs
)
