param($Params)
$target = Find-CsiTarget $Params.targetName
if (-not $target) {
    Stop-CsiOperation 'NotFound' "target $($Params.targetName) not found"
}
if (-not (Find-CsiVirtualDisk $Params.path)) {
    Stop-CsiOperation 'NotFound' "virtual disk $($Params.path) not found"
}
if (@($target.LunMappings | Where-Object { $_ -and ($_.Path -eq $Params.path -or $_.Lun -eq $Params.lun) })) {
    Stop-CsiOperation 'AlreadyExists' "target $($Params.targetName) already maps $($Params.path) or LUN $($Params.lun)"
}
Add-IscsiVirtualDiskTargetMapping -TargetName $Params.targetName -Path $Params.path -Lun $Params.lun | Out-Null
