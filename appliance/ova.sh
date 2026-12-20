#!/bin/bash
#
# Makes the OVA for VMware and VirtualBox from a disk:
#
#   appliance/ova.sh DISK OUT.ova NAME VERSION
#
# OVF 1.0 tar order: .ovf descriptor first, .mf SHA-256 manifest second,
# streamOptimized VMDK last. Hardware: BIOS, LSI Logic SCSI, E1000 NIC,
# CPUs and RAM from base.env.

set -Eeuo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=appliance/base.env
. "$here/base.env"

disk=${1:?usage: ova.sh DISK OUT.ova NAME VERSION}
out=${2:?usage: ova.sh DISK OUT.ova NAME VERSION}
name=${3:?usage: ova.sh DISK OUT.ova NAME VERSION}
version=${4:?usage: ova.sh DISK OUT.ova NAME VERSION}

dir=$(mktemp -d "$(dirname "$out")/.ova.XXXXXX")
trap 'rm -rf "$dir"' EXIT

vmdk=$name-disk1.vmdk
qemu-img convert -q -O vmdk -o subformat=streamOptimized,adapter_type=lsilogic "$disk" "$dir/$vmdk"
capacity=$(qemu-img info "$disk" | sed -n 's/^virtual size: .*(\([0-9]*\) bytes).*/\1/p')
size=$(stat -c %s "$dir/$vmdk")
[ -n "$capacity" ] || {
	echo "ova.sh: the disk's size does not read." >&2
	exit 1
}

cat >"$dir/$name.ovf" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<Envelope xmlns="http://schemas.dmtf.org/ovf/envelope/1" xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1" xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData" xmlns:vssd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_VirtualSystemSettingData" xmlns:vmw="http://www.vmware.com/schema/ovf" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <References>
    <File ovf:href="$vmdk" ovf:id="file1" ovf:size="$size"/>
  </References>
  <DiskSection>
    <Info>The virtual disk</Info>
    <Disk ovf:capacity="$capacity" ovf:capacityAllocationUnits="byte" ovf:diskId="vmdisk1" ovf:fileRef="file1" ovf:format="http://www.vmware.com/interfaces/specifications/vmdk.html#streamOptimized"/>
  </DiskSection>
  <NetworkSection>
    <Info>The network</Info>
    <Network ovf:name="VM Network">
      <Description>Network interface for remote desktop clients and the web console</Description>
    </Network>
  </NetworkSection>
  <VirtualSystem ovf:id="$name">
    <Info>NeoDesk $version</Info>
    <Name>NeoDesk</Name>
    <ProductSection>
      <Info>The product</Info>
      <Product>NeoDesk</Product>
      <Version>$version</Version>
      <ProductUrl>https://neode.sk</ProductUrl>
    </ProductSection>
    <OperatingSystemSection ovf:id="96" vmw:osType="debian12_64Guest">
      <Info>Debian GNU/Linux 13, 64-bit</Info>
    </OperatingSystemSection>
    <VirtualHardwareSection>
      <Info>The virtual hardware</Info>
      <System>
        <vssd:ElementName>Virtual hardware family</vssd:ElementName>
        <vssd:InstanceID>0</vssd:InstanceID>
        <vssd:VirtualSystemIdentifier>$name</vssd:VirtualSystemIdentifier>
        <vssd:VirtualSystemType>vmx-14</vssd:VirtualSystemType>
      </System>
      <Item>
        <rasd:AllocationUnits>hertz * 10^6</rasd:AllocationUnits>
        <rasd:Description>Number of virtual CPUs</rasd:Description>
        <rasd:ElementName>$VM_CPUS virtual CPUs</rasd:ElementName>
        <rasd:InstanceID>1</rasd:InstanceID>
        <rasd:ResourceType>3</rasd:ResourceType>
        <rasd:VirtualQuantity>$VM_CPUS</rasd:VirtualQuantity>
      </Item>
      <Item>
        <rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits>
        <rasd:Description>Memory size</rasd:Description>
        <rasd:ElementName>$VM_MEMORY_MB MB of memory</rasd:ElementName>
        <rasd:InstanceID>2</rasd:InstanceID>
        <rasd:ResourceType>4</rasd:ResourceType>
        <rasd:VirtualQuantity>$VM_MEMORY_MB</rasd:VirtualQuantity>
      </Item>
      <Item>
        <rasd:Address>0</rasd:Address>
        <rasd:Description>SCSI controller</rasd:Description>
        <rasd:ElementName>SCSI controller 0</rasd:ElementName>
        <rasd:InstanceID>3</rasd:InstanceID>
        <rasd:ResourceSubType>lsilogic</rasd:ResourceSubType>
        <rasd:ResourceType>6</rasd:ResourceType>
      </Item>
      <Item>
        <rasd:AddressOnParent>0</rasd:AddressOnParent>
        <rasd:ElementName>Hard disk 1</rasd:ElementName>
        <rasd:HostResource>ovf:/disk/vmdisk1</rasd:HostResource>
        <rasd:InstanceID>4</rasd:InstanceID>
        <rasd:Parent>3</rasd:Parent>
        <rasd:ResourceType>17</rasd:ResourceType>
      </Item>
      <Item>
        <rasd:AddressOnParent>7</rasd:AddressOnParent>
        <rasd:AutomaticAllocation>true</rasd:AutomaticAllocation>
        <rasd:Connection>VM Network</rasd:Connection>
        <rasd:Description>E1000 network card</rasd:Description>
        <rasd:ElementName>Network adapter 1</rasd:ElementName>
        <rasd:InstanceID>5</rasd:InstanceID>
        <rasd:ResourceSubType>E1000</rasd:ResourceSubType>
        <rasd:ResourceType>10</rasd:ResourceType>
      </Item>
    </VirtualHardwareSection>
  </VirtualSystem>
</Envelope>
EOF

(
	cd "$dir"
	for f in "$name.ovf" "$vmdk"; do
		printf 'SHA256(%s)= %s\n' "$f" "$(sha256sum "$f" | cut -d' ' -f1)"
	done >"$name.mf"
	tar --format=ustar --owner=0 --group=0 --numeric-owner -cf "$out.part" "$name.ovf" "$name.mf" "$vmdk"
)
mv "$out.part" "$out"
