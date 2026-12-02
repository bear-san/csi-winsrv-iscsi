param($Params)
$setting = Get-IscsiTargetServerSetting
@{
    portals = @($setting.Portals | Where-Object { $_ -and $_.Enabled } | ForEach-Object {
            [pscustomobject]@{ address = [string]$_.IPEndpoint.Address; port = [int]$_.IPEndpoint.Port }
        })
}
