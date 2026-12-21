// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-msk-iam-sasl-signer-go/signer"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	saslaws "github.com/twmb/franz-go/pkg/sasl/aws"
	"github.com/twmb/franz-go/pkg/sasl/oauth"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// MSK's IAM access control (#48): SASL signed with AWS credentials, on 9098
// over TLS. Two mechanisms carry the same SigV4 signature, and clients use
// both: AWS_MSK_IAM (franz-go's, every Go service) and OAUTHBEARER (AWS's
// signer library, the Java, Node and .NET clients). The settings:
//
//	kafka.sasl_mechanism            AWS_MSK_IAM or OAUTHBEARER
//	kafka.aws_access_key_id,        static credentials; without them, the
//	kafka.aws_secret_access_key,    standard AWS chain (environment, shared
//	kafka.aws_session_token         config and credentials files, SSO, IMDS)
//	kafka.aws_region                OAUTHBEARER's signing region; default the
//	                                chain's
//
// They sign for the broker the client dials, which is what MSK, and a
// localiam-fronted stand-in at MSK's names, check. TLS is on whether or not
// kafka.tls says so: MSK offers IAM over TLS only.
const (
	mechMSKIAM      = "AWS_MSK_IAM"
	mechOAuthBearer = "OAUTHBEARER"
)

// kafkaIAMKeys are the settings an IAM mechanism takes.
var kafkaIAMKeys = []string{"aws_access_key_id", "aws_secret_access_key", "aws_session_token", "aws_region"}

// kafkaKeys are every setting the kafka endpoint takes beyond settingKeys.
var kafkaKeys = append([]string{"sasl_mechanism", brokerMapKey}, kafkaIAMKeys...)

func iamMechanism(m string) bool { return m == mechMSKIAM || m == mechOAuthBearer }

// kafkaIAM is the SASL option for an IAM mechanism.
func kafkaIAM(ctx context.Context, set *clientSettings, mechanism string, eps map[string]string) ([]kgo.Opt, error) {
	if set.username != "" {
		return nil, fmt.Errorf("kafka.username is for SCRAM and PLAIN; %s signs with AWS credentials", mechanism)
	}
	if set.tls == nil {
		set.tls = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	m, err := mskIAMMechanism(ctx, mechanism, eps)
	if err != nil {
		return nil, err
	}
	return []kgo.Opt{kgo.SASL(m)}, nil
}

// mskIAMMechanism is the SASL mechanism, signing with the settings' or the
// chain's credentials.
func mskIAMMechanism(ctx context.Context, mechanism string, eps map[string]string) (sasl.Mechanism, error) {
	creds, region, err := mskCredentials(ctx, eps)
	if err != nil {
		return nil, err
	}
	if mechanism == mechMSKIAM {
		return saslaws.ManagedStreamingIAM(func(ctx context.Context) (saslaws.Auth, error) {
			c, err := creds.Retrieve(ctx)
			if err != nil {
				return saslaws.Auth{}, fmt.Errorf("aws credentials: %w", err)
			}
			return saslaws.Auth{AccessKey: c.AccessKeyID, SecretKey: c.SecretAccessKey, SessionToken: c.SessionToken}, nil
		}), nil
	}
	if region == "" {
		return nil, errors.New("kafka.sasl_mechanism OAUTHBEARER needs a region: set kafka.aws_region or AWS_REGION")
	}
	return oauth.Oauth(func(ctx context.Context) (oauth.Auth, error) {
		tok, _, err := signer.GenerateAuthTokenFromCredentialsProvider(ctx, region, creds)
		if err != nil {
			return oauth.Auth{}, fmt.Errorf("signing an MSK token: %w", err)
		}
		return oauth.Auth{Token: tok}, nil
	}), nil
}

// mskCredentials are the settings' static credentials, else the standard
// chain's, and the region to sign OAUTHBEARER tokens in. Credentials are
// retrieved at each authentication, so a chain's refresh is followed.
func mskCredentials(ctx context.Context, eps map[string]string) (aws.CredentialsProvider, string, error) {
	get := func(k string) string { return strings.TrimSpace(eps[chaos.EndpointKafka+"."+k]) }
	id, secret, token, region := get("aws_access_key_id"), eps[chaos.EndpointKafka+".aws_secret_access_key"],
		eps[chaos.EndpointKafka+".aws_session_token"], get("aws_region")
	switch {
	case id != "" && secret != "":
		return credentials.NewStaticCredentialsProvider(id, secret, token), region, nil
	case id != "" || secret != "" || token != "":
		return nil, "", errors.New("kafka.aws_access_key_id and kafka.aws_secret_access_key go together")
	}
	var opts []func(*awsconfig.LoadOptions) error
	if region != "" {
		opts = append(opts, awsconfig.WithRegion(region))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, "", fmt.Errorf("aws config: %w", err)
	}
	return cfg.Credentials, cfg.Region, nil
}
