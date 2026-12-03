param($Params)
$disk = Find-CsiVirtualDisk $Params.path
if (-not $disk) {
    Stop-CsiOperation 'NotFound' "virtual disk $($Params.path) not found"
}
ConvertTo-CsiVirtualDisk $disk
