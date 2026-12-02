terraform {
  required_version = ">= 1.5"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }

  # Remote state: uncomment and fill in for a real deployment.
  # backend "s3" {
  #   bucket         = "<state-bucket>"
  #   key            = "network/prod.tfstate"
  #   region         = "us-east-1"
  #   dynamodb_table = "<lock-table>"
  #   encrypt        = true
  # }
}

provider "aws" {
  region = var.region
  default_tags {
    tags = local.tags
  }
}

locals {
  tags = { Project = var.name, ManagedBy = "terraform" }
}

variable "name" {
  type    = string
  default = "cloudnet"
}

variable "region" {
  type    = string
  default = "us-east-1"
}

variable "vpc_cidr" {
  description = "Generate with: go run ./cmd/netplan -format tfvars"
  type        = string
}

variable "subnets" {
  type = map(object({
    cidr   = string
    az     = string
    tier   = string
    public = bool
  }))
}

variable "app_port" {
  type    = number
  default = 8080
}

variable "artifact_url" {
  description = "Where the backend binary (cmd/backend, linux/amd64) is published."
  type        = string
}

variable "certificate_arn" {
  type    = string
  default = null
}

variable "public_domain" {
  description = "Public DNS zone to create, e.g. example.com. Null skips public DNS."
  type        = string
  default     = null
}

variable "nat_mode" {
  type    = string
  default = "per_az"
}

module "vpc" {
  source   = "../../modules/vpc"
  name     = var.name
  vpc_cidr = var.vpc_cidr
  subnets  = var.subnets
  nat_mode = var.nat_mode
  tags     = local.tags
}

module "security" {
  source   = "../../modules/security"
  name     = var.name
  vpc_id   = module.vpc.vpc_id
  app_port = var.app_port
  tags     = local.tags
}

module "alb" {
  source               = "../../modules/alb"
  name                 = var.name
  vpc_id               = module.vpc.vpc_id
  subnet_ids           = module.vpc.public_subnet_ids
  security_group_ids   = [module.security.alb_sg_id]
  certificate_arn      = var.certificate_arn
  default_target_group = "web"
  tags                 = local.tags

  target_groups = {
    web = { port = var.app_port }
    api = { port = var.app_port, algorithm = "round_robin" }
  }

  rules = [
    { name = "api", priority = 10, target_group = "api", path_patterns = ["/api/*"] },
  ]
}

module "web" {
  source                  = "../../modules/compute"
  name                    = "${var.name}-web"
  subnet_ids              = module.vpc.private_subnet_ids
  security_group_ids      = [module.security.app_sg_id]
  target_group_arn        = module.alb.target_group_arns["web"]
  alb_arn_suffix          = module.alb.arn_suffix
  target_group_arn_suffix = module.alb.target_group_arn_suffixes["web"]
  app_port                = var.app_port
  artifact_url            = var.artifact_url
  tags                    = local.tags
}

module "api" {
  source                  = "../../modules/compute"
  name                    = "${var.name}-api"
  subnet_ids              = module.vpc.private_subnet_ids
  security_group_ids      = [module.security.app_sg_id]
  target_group_arn        = module.alb.target_group_arns["api"]
  alb_arn_suffix          = module.alb.arn_suffix
  target_group_arn_suffix = module.alb.target_group_arn_suffixes["api"]
  app_port                = var.app_port
  artifact_url            = var.artifact_url
  tags                    = local.tags
}

module "dns" {
  source           = "../../modules/dns"
  vpc_id           = module.vpc.vpc_id
  public_zone_name = var.public_domain
  tags             = local.tags

  health_checks = var.public_domain == null ? {} : {
    app = { fqdn = "app.${var.public_domain}", port = var.certificate_arn == null ? 80 : 443, type = var.certificate_arn == null ? "HTTP" : "HTTPS" }
  }

  alias_records = var.public_domain == null ? {} : {
    app = {
      name                   = "app.${var.public_domain}"
      target_dns             = module.alb.dns_name
      target_zone_id         = module.alb.zone_id
      evaluate_target_health = true
    }
  }
}

output "alb_dns_name" {
  value = module.alb.dns_name
}

output "nat_public_ips" {
  value = module.vpc.nat_public_ips
}

output "name_servers" {
  value = module.dns.public_name_servers
}
