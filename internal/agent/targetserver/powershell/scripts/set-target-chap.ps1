param($Params)
if (-not (Find-CsiTarget $Params.name)) {
    Stop-CsiOperation 'NotFound' "target $($Params.name) not found"
}

function New-CsiCredential($Credential) {
    $secret = ConvertTo-SecureString -String ([string]$Credential.secret) -AsPlainText -Force
    New-Object System.Management.Automation.PSCredential([string]$Credential.username, $secret)
}

# V17: assumes the switches can be turned off without passing credentials.
$settings = @{
    TargetName        = $Params.name
    EnableChap        = [bool]$Params.chap
    EnableReverseChap = [bool]$Params.reverseChap
}
if ($Params.chap) {
    $settings.Chap = New-CsiCredential $Params.chap
}
if ($Params.reverseChap) {
    $settings.ReverseChap = New-CsiCredential $Params.reverseChap
}
Set-IscsiServerTarget @settings | Out-Null
