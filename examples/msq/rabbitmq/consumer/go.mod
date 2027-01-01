module github.com/joaoprofile/gofi-sdk-go/examples/msq/rabbitmq/consumer

go 1.27.5

require (
	github.com/joaoprofile/gofi-sdk-go/gofi v0.2.29
	github.com/joaoprofile/gofi-sdk-go/msq v0.2.29
	github.com/joaoprofile/gofi-sdk-go/msq/provider/rabbitmq v0.2.29
	github.com/joaoprofile/gofi-sdk-go/obs v0.2.29
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/joaoprofile/gofi-sdk-go/base v0.2.29 // indirect
	github.com/joho/godotenv v1.5.1 // indirect
	github.com/rabbitmq/amqp091-go v1.14.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/otel v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
)

replace (
	github.com/joaoprofile/gofi-sdk-go/base => ../../../../base
	github.com/joaoprofile/gofi-sdk-go/gofi => ../../../../gofi
	github.com/joaoprofile/gofi-sdk-go/iam => ../../../../iam
	github.com/joaoprofile/gofi-sdk-go/msq => ../../../../msq
	github.com/joaoprofile/gofi-sdk-go/msq/provider/rabbitmq => ../../../../msq/provider/rabbitmq
	github.com/joaoprofile/gofi-sdk-go/netx => ../../../../netx
	github.com/joaoprofile/gofi-sdk-go/obs => ../../../../obs
	github.com/joaoprofile/gofi-sdk-go/sqln => ../../../../sqln
)
