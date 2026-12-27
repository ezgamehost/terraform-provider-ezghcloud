# In EZGH Object Storage, protected: nobody can delete a recovery point until 30 days after its backup finished.
# The default for a new vault is Standard.
resource "ezghcloud_backups_vault" "example" {
  project_id             = ezghcloud_project.example.id
  name                   = "main"
  minimum_retention_days = 30
}

# Where Economy is available, use a separate vault to keep existing recovery points.
# Changing storage_tier on an existing vault replaces it.
resource "ezghcloud_backups_vault" "archive" {
  project_id   = ezghcloud_project.example.id
  name         = "archive"
  storage_tier = "economy"
}

# In your own bucket. The secret access key is never stored in the plan or state: change
# secret_access_key_version to send a new one.
resource "ezghcloud_backups_vault" "offsite" {
  project_id = ezghcloud_project.example.id
  name       = "offsite"
  s3 = {
    endpoint                  = "https://s3.example.com"
    region                    = "us-east-1"
    bucket                    = "example-backups"
    access_key_id             = var.backups_access_key_id
    secret_access_key         = var.backups_secret_access_key
    secret_access_key_version = 1
  }
}
