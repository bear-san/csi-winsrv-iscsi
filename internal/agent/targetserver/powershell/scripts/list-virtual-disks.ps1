param($Params)
# Wrapped in an object so that a single disk still serializes as an array.
@{ disks = @(Get-IscsiVirtualDisk | Where-Object { $_ } | ForEach-Object { ConvertTo-CsiVirtualDisk $_ }) }
