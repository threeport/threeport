package cmd

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cli "github.com/threeport/threeport/pkg/cli/v0"
)

// TestDefinedInstanceDeleteAcceptsName covers the defined-instance delete
// commands: each takes --name on the same variable its get command reads, and
// --name together with --config is rejected.
func TestDefinedInstanceDeleteAcceptsName(t *testing.T) {
	cases := []struct {
		deleteCmd *cobra.Command
		getCmd    *cobra.Command
		name      *string
	}{
		{DeleteAwsEksKubernetesRuntimeCmd, GetAwsEksKubernetesRuntimesCmd, &awsName},
		{DeleteControlPlaneCmd, GetControlPlanesCmd, &controlPlaneName},
		{DeleteDomainNameCmd, GetDomainNamesCmd, &gatewayName},
		{DeleteGatewayCmd, GetGatewaysCmd, &gatewayName},
		{DeleteGcpGkeKubernetesRuntimeCmd, GetGcpGkeKubernetesRuntimesCmd, &gcpName},
		{DeleteHelmWorkloadCmd, GetHelmWorkloadsCmd, &helmWorkloadName},
		{DeleteKubernetesRuntimeCmd, GetKubernetesRuntimesCmd, &kubernetesRuntimeName},
		{DeleteKubernetesWorkloadCmd, GetKubernetesWorkloadsCmd, &k8sWorkloadName},
		{DeleteMachineRuntimeCmd, GetMachineRuntimesCmd, &machineRuntimeName},
		{DeleteMachineWorkloadCmd, GetMachineWorkloadsCmd, &machineWorkloadName},
		{DeleteObservabilityStackCmd, GetObservabilityStacksCmd, &observabilityName},
		{DeleteOciOkeKubernetesRuntimeCmd, GetOciOkeKubernetesRuntimesCmd, &ociName},
		{DeleteSecretCmd, GetSecretsCmd, &secretName},
		{DeleteTerraformCmd, GetTerraformsCmd, &terraformName},
	}

	for _, tc := range cases {
		t.Run(tc.deleteCmd.Use, func(t *testing.T) {
			flag := tc.deleteCmd.Flags().Lookup("name")
			require.NotNil(t, flag, "delete %s has no --name flag", tc.deleteCmd.Use)
			assert.Equal(t, "n", flag.Shorthand)

			// the delete and get commands write the same variable
			original := *tc.name
			t.Cleanup(func() { *tc.name = original })
			require.NoError(t, tc.deleteCmd.Flags().Set("name", "from-delete"))
			assert.Equal(t, "from-delete", *tc.name)
			require.NoError(t, tc.getCmd.Flags().Set("name", "from-get"))
			assert.Equal(t, "from-get", *tc.name)
		})
	}

	require.Error(t, cli.ValidateConfigNameFlags("config.yaml", "some-name", "control plane"))
	require.NoError(t, cli.ValidateConfigNameFlags("", "some-name", "control plane"))
	require.NoError(t, cli.ValidateConfigNameFlags("config.yaml", "", "control plane"))
}
