// Copyright © 2026 Cisco Systems Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package config

import (
	"fmt"
	"strings"

	"github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
)

func Load(filePath ...string) (*Config, error) {
	viper.SetOptions(viper.KeyDelimiter("::"))

	if len(filePath) > 0 && filePath[0] != "" {
		viper.SetConfigFile(filePath[0])
	} else {
		// Production defaults
		viper.SetConfigName("config")
		viper.SetConfigType("yaml")
		viper.AddConfigPath(".")
	}

	// Setup Environment Variables
	viper.SetEnvKeyReplacer(strings.NewReplacer("::", "_", ".", "_")) // allow DEVICE_ADDRESS for device::address
	viper.AutomaticEnv()

	// Read the config file
	if err := viper.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("error reading config file: %w", err)
		}
		// It's okay if file is missing; we can rely on ENV
	}

	// Unmarshal into struct
	var cfg Config
	if err := viper.UnmarshalExact(&cfg); err != nil {
		return nil, fmt.Errorf("unable to decode into struct: %w", err)
	}

	// UnmarshalExact enumerates leaf keys, so an explicit xe: {} (or
	// xe: {networking: {}} from the controller) can disappear. Decode
	// the original section only when there were no leaf values.
	if cfg.Device.Driver == v1alpha1.DeviceDriverXE && cfg.Device.XE == nil && viper.InConfig("device::xe") {
		if err := viper.UnmarshalKey("device::xe", &cfg.Device.XE, func(dc *mapstructure.DecoderConfig) {
			dc.ErrorUnused = true
		}); err != nil {
			return nil, fmt.Errorf("unable to decode xe config: %w", err)
		}
	}

	// Validate driver-specific config
	if err := validateDeviceSpec(&cfg.Device); err != nil {
		return nil, err
	}

	SetDeviceDefaults(&cfg.Device)

	return &cfg, nil
}

// validateDeviceSpec validates common and driver-specific DeviceSpec fields.
func validateDeviceSpec(spec *v1alpha1.DeviceSpec) error {
	if err := spec.AppArtifacts.Validate(); err != nil {
		return fmt.Errorf("invalid appArtifacts config: %w", err)
	}
	if spec.TLS != nil && spec.TLS.CASecretRef != nil {
		return fmt.Errorf("device TLS caSecretRef must be resolved by the CiscoDevice controller; local configuration uses caFile")
	}
	if err := spec.GNOI.Validate(); err != nil {
		return fmt.Errorf("invalid gNOI config: %w", err)
	}
	provisioningConfigured := spec.XE != nil && spec.XE.GNOI != nil && spec.XE.GNOI.CertificateProvisioning != nil
	if spec.Driver != v1alpha1.DeviceDriverXE && provisioningConfigured {
		return fmt.Errorf("gNOI certificate provisioning is supported only for driver XE")
	}
	if spec.GNOI != nil && spec.GNOI.TLS != nil && provisioningConfigured {
		return fmt.Errorf("spec.gnoi.tls and spec.xe.gnoi.certificateProvisioning cannot both be configured")
	}
	if spec.GNOI != nil && spec.GNOI.TransportSecurity == v1alpha1.GNOITransportSecurityTLS && spec.GNOI.TLS == nil && !provisioningConfigured && spec.TLS != nil && spec.TLS.InsecureSkipVerify {
		return fmt.Errorf("explicit secure gNOI requires system or verified shared TLS, spec.gnoi.tls, or IOS XE certificate provisioning trust")
	}

	switch spec.Driver {
	case v1alpha1.DeviceDriverXE:
		if spec.XE == nil {
			return fmt.Errorf("driver XE requires xe config section")
		}
		if err := spec.XE.GNOI.Validate(spec.GNOI); err != nil {
			return fmt.Errorf("invalid XE gNOI config: %w", err)
		}
		if spec.XE.Networking.Interface != nil {
			if err := spec.XE.Networking.Interface.Validate(); err != nil {
				return fmt.Errorf("invalid XE interface config: %w", err)
			}
		}
	case v1alpha1.DeviceDriverFAKE:
		// No extra validation needed
	default:
		// Future drivers: XR, NXOS
	}
	return nil
}

func SetDeviceDefaults(spec *v1alpha1.DeviceSpec) error {
	// AP CAF always uses HTTPS, independently of the shared IOS-XE defaults.
	// Preserve CA and verification settings even when enabled was omitted.
	if spec.Driver == v1alpha1.DeviceDriverAP {
		if spec.Port == 0 {
			spec.Port = 8443
		}
		if spec.TLS == nil {
			spec.TLS = &v1alpha1.TLSConfig{}
		}
		spec.TLS.Enabled = true
		return nil
	}
	// Apply default if Port is not explicitly set (is 0)
	if spec.Port == 0 {
		if spec.TLS == nil || !spec.TLS.Enabled {
			spec.TLS = &v1alpha1.TLSConfig{
				Enabled: false,
			}
			spec.Port = 80
		} else {
			spec.TLS.Enabled = true
			spec.Port = 443
		}
	}

	if spec.TLS == nil {
		spec.TLS = &v1alpha1.TLSConfig{
			Enabled: false,
		}
	}

	return nil
}
