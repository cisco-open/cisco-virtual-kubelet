# Configure NX-OS with a manifest

This Beta example creates a single lab VLAN using native CVK intent. Use an
[enrolled NX-OS device](../getting-started.md#deploying-to-nx-os-beta) with
a trusted NX-API HTTPS endpoint, REST/DME write access and an
[admitted release](../reference/families-nxos.md#device-release-gate).
A working app-hosting connection alone does not establish DME access.

## Check the VLAN

On the Nexus switch run `show version` and `show vlan brief`. Record the
current state and choose an unused VLAN ID permitted by your platform and
site policy. Check `kubectl -n default get nxosconfigs` for an existing owner.
Change `deviceRef.name` to your enrolled switch and use its namespace.

[Download nxos-vlan.yaml](manifests/nxos-vlan.yaml)

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: NXOSConfig
metadata:
  name: nexus-lab-vlan
  namespace: default
spec:
  deviceRef:
    name: nexus9300v-01
  managedFamilies:
    - vlan
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      vlan:
        vlans:
          - id: 3903
            name: CVK_LAB
```

The outer `vlan` selects the writer and `vlans` is the list of VLANs to
manage. This file leaves interface membership and admin state alone.
`report` governs subsequent drift. The first apply can change the switch
even when `writeStartup` is false.

## Apply and verify

Check admission first. Proceed to the live apply only on your lab switch.

```bash
kubectl apply --dry-run=server -f nxos-vlan.yaml
kubectl apply -f nxos-vlan.yaml
kubectl -n default get nxosconfig nexus-lab-vlan -w
```

Stop the watch at `InSync` and confirm `show vlan id 3903` lists `CVK_LAB`.
If reconciliation stalls, inspect `kubectl -n default describe nxosconfig nexus-lab-vlan`.
Check the reported release, family and NX-API error before retrying.

## Clean up

Delete this lab intent with `kubectl delete -f nxos-vlan.yaml`. Check the
switch again and remove only the new VLAN if it remains unused. NX-OS writes
can partially succeed and have no revision rollback. Follow
[NX-OS recovery](../nxos-recovery.md) to compare and restore saved state.

For feature switches, interfaces and imported models, see the
[NX-OS family reference](../reference/families-nxos.md).
