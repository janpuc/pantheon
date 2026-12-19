package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/workflow"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func initLiveApps(ctx context.Context, store *brain.Store, gitBaseURL string) (workflow.LiveAppsConfig, error) {
	cfg := workflow.LiveAppsConfig{
		Enabled:            strings.EqualFold(envTrim("PANTHEON_LIVE_APPS_ENABLED"), "true"),
		Namespace:          envTrim("PANTHEON_LIVE_APPS_NAMESPACE"),
		AppsDomain:         envTrim("PANTHEON_LIVE_APPS_DOMAIN"),
		GatewayName:        envTrim("PANTHEON_LIVE_APPS_GATEWAY_NAME"),
		GatewayNamespace:   envTrim("PANTHEON_LIVE_APPS_GATEWAY_NAMESPACE"),
		GatewaySectionName: envTrim("PANTHEON_LIVE_APPS_GATEWAY_SECTION_NAME"),
		StorageClass:       envTrim("PANTHEON_LIVE_APPS_STORAGE_CLASS"),
		StorageSize:        envTrim("PANTHEON_LIVE_APPS_STORAGE_SIZE"),
		GitBaseURL:         envOr("PANTHEON_LIVE_APPS_GIT_URL", gitBaseURL),
	}
	if !cfg.Enabled {
		return cfg, nil
	}
	if cfg.AppsDomain == "" {
		return cfg, errors.New("live apps require PANTHEON_LIVE_APPS_DOMAIN")
	}
	kube, err := rest.InClusterConfig()
	if err != nil {
		return cfg, fmt.Errorf("live apps in-cluster config: %w", err)
	}
	kube.Timeout = 15 * time.Second
	cfg.Client, err = dynamic.NewForConfig(kube)
	if err != nil {
		return cfg, fmt.Errorf("live apps Kubernetes client: %w", err)
	}
	cfg.Credentials, err = loadLiveDeployCredentials(ctx, store)
	return cfg, err
}

func loadLiveDeployCredentials(ctx context.Context, store *brain.Store) (*auth.DeployCredentials, error) {
	const metaKey = "live_apps_deploy_key"
	value, err := store.GetMeta(ctx, metaKey)
	if err != nil {
		return nil, errors.New("read live apps deploy key")
	}
	if value == "" {
		var key [32]byte
		if _, err := rand.Read(key[:]); err != nil {
			return nil, errors.New("generate live apps deploy key")
		}
		if err := store.InitMeta(ctx, metaKey, base64.RawStdEncoding.EncodeToString(key[:])); err != nil {
			return nil, errors.New("store live apps deploy key")
		}
		value, err = store.GetMeta(ctx, metaKey)
		if err != nil {
			return nil, errors.New("read initialized live apps deploy key")
		}
	}
	key, err := base64.RawStdEncoding.DecodeString(value)
	if err != nil || len(key) != 32 {
		return nil, errors.New("invalid live apps deploy key in metadata")
	}
	return auth.NewDeployCredentials(key), nil
}
