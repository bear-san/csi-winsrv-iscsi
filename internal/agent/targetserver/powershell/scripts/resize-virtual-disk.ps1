param($Params)
if (-not (Find-CsiVirtualDisk $Params.path)) {
    Stop-CsiOperation 'NotFound' "virtual disk $($Params.path) not found"
}
$size = [uint64]::Parse($Params.sizeBytes, [Globalization.CultureInfo]::InvariantCulture)
Resize-IscsiVirtualDisk -Path $Params.path -SizeBytes $size | Out-Null
