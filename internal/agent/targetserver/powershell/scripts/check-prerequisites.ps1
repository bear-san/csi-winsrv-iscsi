param($Params)
$feature = Get-WindowsFeature -Name FS-iSCSITarget-Server
if (-not $feature -or -not $feature.Installed) {
    Stop-CsiOperation 'FailedPrecondition' 'the iSCSI Target Server role service (FS-iSCSITarget-Server) is not installed'
}
Import-Module IscsiTarget
$service = Get-Service -Name WinTarget
if ([string]$service.Status -ne 'Running') {
    Stop-CsiOperation 'FailedPrecondition' "the WinTarget service is $($service.Status)"
}
