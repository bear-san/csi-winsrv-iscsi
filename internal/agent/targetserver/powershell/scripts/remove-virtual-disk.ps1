param($Params)
if (-not (Find-CsiVirtualDisk $Params.path)) {
    Stop-CsiOperation 'NotFound' "virtual disk $($Params.path) not found"
}
Remove-IscsiVirtualDisk -Path $Params.path | Out-Null
