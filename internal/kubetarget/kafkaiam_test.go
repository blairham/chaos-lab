// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

const iamBroker = "b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com"

func iamEndpoints(mech string, kv ...string) map[string]string {
	eps := map[string]string{"kafka": iamBroker + ":9098", "kafka.sasl_mechanism": mech}
	for i := 0; i+1 < len(kv); i += 2 {
		eps["kafka."+kv[i]] = kv[i+1]
	}
	return eps
}

// noAWSConfig keeps the default chain off this machine's AWS config.
func noAWSConfig(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	for _, k := range []string{
		"AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
		"AWS_REGION", "AWS_DEFAULT_REGION", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
	} {
		t.Setenv(k, "")
	}
}

// firstMessage is what the mechanism sends the broker first.
func firstMessage(t *testing.T, eps map[string]string) string {
	t.Helper()
	m, err := mskIAMMechanism(t.Context(), strings.ToUpper(eps["kafka.sasl_mechanism"]), eps)
	if err != nil {
		t.Fatal(err)
	}
	_, msg, err := m.Authenticate(t.Context(), iamBroker+":9098")
	if err != nil {
		t.Fatal(err)
	}
	return string(msg)
}

// AWS_MSK_IAM signs for the broker dialed, with the settings' key.
func TestKafkaMSKIAMSignsForTheBroker(t *testing.T) {
	noAWSConfig(t)
	var p map[string]string
	if err := json.Unmarshal([]byte(firstMessage(t, iamEndpoints("aws_msk_iam",
		"aws_access_key_id", "AKIDSTATIC", "aws_secret_access_key", "s", "aws_session_token", "tok"))), &p); err != nil {
		t.Fatal(err)
	}
	if p["host"] != iamBroker || !strings.HasPrefix(p["x-amz-credential"], "AKIDSTATIC/") ||
		!strings.Contains(p["x-amz-credential"], "/us-east-1/kafka-cluster/") || p["x-amz-security-token"] != "tok" ||
		p["action"] != "kafka-cluster:Connect" {
		t.Errorf("payload %v", p)
	}
}

// OAUTHBEARER's token is a presigned URL, with the chain's key and region
// when the settings give none.
func TestKafkaOAuthBearerUsesTheChain(t *testing.T) {
	noAWSConfig(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDCHAIN")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s")
	t.Setenv("AWS_REGION", "eu-west-1")
	msg := firstMessage(t, iamEndpoints("OAUTHBEARER"))
	_, tok, ok := strings.Cut(msg, "auth=Bearer ")
	if !ok {
		t.Fatalf("first message %q", msg)
	}
	tok, _, _ = strings.Cut(tok, "\x01")
	raw, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if c := u.Query().Get("X-Amz-Credential"); !strings.HasPrefix(c, "AKIDCHAIN/") || !strings.Contains(c, "/eu-west-1/") {
		t.Errorf("credential %q in %s", c, raw)
	}
}

// An IAM mechanism turns TLS on and refuses settings that are not its own.
func TestKafkaIAMSettings(t *testing.T) {
	noAWSConfig(t)
	set := &clientSettings{}
	if _, err := kafkaIAM(t.Context(), set, mechMSKIAM, iamEndpoints(mechMSKIAM,
		"aws_access_key_id", "a", "aws_secret_access_key", "s")); err != nil || set.tls == nil {
		t.Errorf("TLS %v, err %v", set.tls, err)
	}
	for name, tc := range map[string]struct {
		set  clientSettings
		eps  map[string]string
		want string
	}{
		"username": {clientSettings{username: "u"}, iamEndpoints(mechMSKIAM), "kafka.username is for SCRAM"},
		"half a key": {
			clientSettings{}, iamEndpoints(mechMSKIAM, "aws_access_key_id", "a"), "go together",
		},
		"no region": {clientSettings{}, iamEndpoints(mechOAuthBearer), "needs a region"},
	} {
		if _, err := kafkaIAM(t.Context(), &tc.set, mechanismOf(tc.eps), tc.eps); err == nil ||
			!strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if _, err := parseSettings(iamEndpoints(mechMSKIAM, "aws_secret_key", "x"), "kafka", kafkaKeys...); err == nil {
		t.Error("a misspelled aws_ setting was accepted")
	}
	for _, k := range kafkaIAMKeys {
		if _, err := parseSettings(iamEndpoints(mechMSKIAM, k, "x"), "kafka", kafkaKeys...); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	set = &clientSettings{}
	if _, err := saslMechanism(t.Context(), set, iamEndpoints("aws_msk_iam",
		"aws_access_key_id", "a", "aws_secret_access_key", "s")); err != nil || set.tls == nil {
		t.Errorf("saslMechanism does not take the IAM path: %v", err)
	}
}

func mechanismOf(eps map[string]string) string { return eps["kafka.sasl_mechanism"] }

// kafka.aws_region picks the chain's signing region.
func TestKafkaOAuthBearerRegionSetting(t *testing.T) {
	noAWSConfig(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDCHAIN")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s")
	_, tok, _ := strings.Cut(firstMessage(t, iamEndpoints("OAUTHBEARER", "aws_region", "ap-south-1")), "auth=Bearer ")
	tok, _, _ = strings.Cut(tok, "\x01")
	raw, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "%2Fap-south-1%2F") {
		t.Errorf("token %s is not signed in ap-south-1", raw)
	}
}
