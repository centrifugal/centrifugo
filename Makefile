export CGO_ENABLED=0

build:
	go build

start:
	centrifugo.exe

# 生成永久连接 token
gentoken:
	.\centrifugo.exe gentoken -c .\config.json -u dms-server-queue --ttl -1 -q --channels '$$device:auth,$$device:event'

# 生成永久订阅 token，channel 必须是 $device:events
gensubtoken:
	.\centrifugo.exe gensubtoken -c .\config.json -u dms-server-queue -s '$$device:events' --ttl -1 -q

# 校验订阅token
checksubtoken:
	.\centrifugo.exe checksubtoken -c .\config.json "token"