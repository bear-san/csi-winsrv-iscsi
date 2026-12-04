param($Params)
# Wrapped in an object so that a single target still serializes as an array.
@{ targets = @(Get-IscsiServerTarget | Where-Object { $_ } | ForEach-Object { ConvertTo-CsiTarget $_ }) }
