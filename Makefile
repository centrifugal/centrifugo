export CGO_ENABLED=0

build:
	go build

# 永久连接 token
gentoken:
	go run . gentoken -c .\config.json -u dms-server-queue --ttl -1 -q

# 永久订阅 token，channel 必须是 $device:events
gensubtoken:
	go run . gensubtoken -c .\config.json -u dms-server-queue -s '$device:events' --ttl -1 -q