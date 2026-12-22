package confighelpers

import (
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
)

func TestGetRedisShardConfigsAWSIAMAuth(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")

	shardConfigs, err := getRedisShardConfigs(configtypes.Redis{
		ClusterAddress: []string{"127.0.0.1:7000,127.0.0.1:7001"},
		User:           "iam-user-01",
		AWSIAMAuth:     configtypes.RedisAWSIAMAuth{Enabled: true, ServerlessCacheName: "cache-01", Region: "us-east-1"},
	})
	require.NoError(t, err)
	require.Len(t, shardConfigs, 1)
	require.NotNil(t, shardConfigs[0].AuthCredentialsFn)
	creds, err := shardConfigs[0].AuthCredentialsFn(centrifuge.RedisAuthCredentialsContext{})
	require.NoError(t, err)
	require.Equal(t, "iam-user-01", creds.Username)
	require.True(t, strings.HasPrefix(creds.Password, "cache-01/?Action=connect&ResourceType=ServerlessCache&User=iam-user-01&"))
	require.False(t, creds.RefreshAfter.IsZero())
}

func TestGetRedisShardConfigsStartupWaitTimeout(t *testing.T) {
	standalone := configtypes.Redis{Address: []string{"redis://127.0.0.1:6379"}}
	cluster := configtypes.Redis{ClusterAddress: []string{"127.0.0.1:7000,127.0.0.1:7001"}}
	sentinel := configtypes.Redis{SentinelAddress: []string{"127.0.0.1:26379"}, SentinelMasterName: "mymaster"}

	for name, redisConf := range map[string]configtypes.Redis{
		"standalone": standalone,
		"cluster":    cluster,
		"sentinel":   sentinel,
	} {
		t.Run(name, func(t *testing.T) {
			shardConfigs, err := getRedisShardConfigs(redisConf)
			require.NoError(t, err)
			require.Len(t, shardConfigs, 1)
			require.Zero(t, shardConfigs[0].StartupWaitTimeout)

			redisConf.StartupWaitTimeout = configtypes.Duration(30 * time.Second)
			shardConfigs, err = getRedisShardConfigs(redisConf)
			require.NoError(t, err)
			require.Len(t, shardConfigs, 1)
			require.Equal(t, 30*time.Second, shardConfigs[0].StartupWaitTimeout)
		})
	}
}

func TestGetRedisShardConfigsBadIAMAuth(t *testing.T) {
	_, err := getRedisShardConfigs(configtypes.Redis{
		Password:   "pass",
		GCPIAMAuth: configtypes.RedisGCPIAMAuth{Enabled: true},
	})
	require.ErrorContains(t, err, "password must not be set")
}

func TestMergeModes(t *testing.T) {
	tests := []struct {
		input    []string
		expected string
	}{
		{
			input:    []string{"cluster", "cluster", "standalone", "sentinel", "sentinel", "cluster"},
			expected: "cluster-x2,standalone,sentinel-x2,cluster",
		},
		{
			input:    []string{"standalone"},
			expected: "standalone",
		},
		{
			input:    []string{"sentinel", "sentinel", "sentinel"},
			expected: "sentinel-x3",
		},
		{
			input:    []string{"cluster", "standalone", "sentinel"},
			expected: "cluster,standalone,sentinel",
		},
		{
			input:    []string{},
			expected: "",
		},
		{
			input:    []string{"a", "a", "a", "b", "b", "c", "a"},
			expected: "a-x3,b-x2,c,a",
		},
		{
			input:    []string{"a", "b", "b", "b", "c", "c", "d", "d", "d", "d"},
			expected: "a,b-x3,c-x2,d-x4",
		},
	}

	for _, test := range tests {
		got := mergeModes(test.input)
		if got != test.expected {
			t.Errorf("mergeModes(%v) = %q; want %q", test.input, got, test.expected)
		}
	}
}

func TestRedisAddressErrorsHidePassword(t *testing.T) {
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	for _, address := range []string{"redis://:s3cret%zz@h:6379", "redis://:s3cret/x@h:6379", "redis://:123/s3cret@h:6379", "redis://:s3cret/x#1%zz@h:6379", "redis://:123/s3cret#x@h:6379"} {
		_, _, err = CentrifugeRedisShards(node, configtypes.Redis{Address: []string{address}})
		require.ErrorContains(t, err, "malformed Redis address")
		require.NotContains(t, err.Error(), "s3cret")
	}
	// Other errors are kept.
	_, _, err = CentrifugeRedisShards(node, configtypes.Redis{Address: []string{"redis://:s3cret@127.0.0.1:1"}})
	require.ErrorContains(t, err, "127.0.0.1:1")
	require.NotContains(t, err.Error(), "s3cret")
}

func TestCheckRedisAddress(t *testing.T) {
	for _, address := range []string{
		"127.0.0.1:6379", "redis://h:6379", "redis://u:p%40%2F@h:6379/3?connect_timeout=5s",
		"rediss+sentinel://h:26379/1?sentinel_master_name=m", "redis+cluster://h:7000?addr=h2:7000", "unix:///var/run/redis.sock", "unix://u:p@/var/run/redis.sock?db=1",
	} {
		require.NoError(t, checkRedisAddress(address), address)
	}
}
