terraform {
  required_version = ">= 1.5"

  required_providers {
    cloudflare = {
      source  = "cloudflare/cloudflare"
      version = "~> 5.0"
    }

    github = {
      source  = "integrations/github"
      version = "~> 6.0"
    }
  }

  # State is in Postgres on xeon, locked there. Run Terraform through vx-tf
  # (Vulnesis/ops tools): onprem/xeon/tfstate/README.md says how.
  backend "pg" {
    schema_name = "belai_site"
  }
}

provider "cloudflare" {
  api_token = var.cloudflare_api_token
}

provider "github" {
  # The repository lives in the Vulnesis org, not the authenticating user's
  # account; pin the owner so repository names resolve there.
  owner = "Vulnesis"
  token = var.github_token
}
