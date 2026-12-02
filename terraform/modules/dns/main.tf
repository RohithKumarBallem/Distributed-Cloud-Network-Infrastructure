terraform {
  required_version = ">= 1.5"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

variable "vpc_id" {
  description = "VPC the private zone is attached to."
  type        = string
}

variable "private_zone_name" {
  description = "Internal service-discovery zone, e.g. svc.internal."
  type        = string
  default     = "svc.internal"
}

variable "public_zone_name" {
  description = "Public domain (a hosted zone is created). Null = no public zone."
  type        = string
  default     = null
}

variable "health_checks" {
  description = "Route 53 health checks keyed by a short id referenced from alias_records."
  type = map(object({
    fqdn          = string
    port          = optional(number, 80)
    type          = optional(string, "HTTP")
    path          = optional(string, "/healthz")
    interval      = optional(number, 30)
    failure_count = optional(number, 3)
  }))
  default = {}
}

variable "alias_records" {
  description = "Public alias records pointing at load balancers, with an optional routing policy."
  type = map(object({
    name                   = string
    target_dns             = string
    target_zone_id         = string
    set_id                 = optional(string)
    policy                 = optional(string, "simple") # simple | weighted | failover | latency
    weight                 = optional(number, 0)
    failover               = optional(string) # PRIMARY | SECONDARY
    region                 = optional(string)
    health_check           = optional(string)
    evaluate_target_health = optional(bool, true)
  }))
  default = {}

  validation {
    condition     = alltrue([for r in values(var.alias_records) : contains(["simple", "weighted", "failover", "latency"], r.policy)])
    error_message = "policy must be simple, weighted, failover or latency."
  }

  validation {
    condition     = alltrue([for r in values(var.alias_records) : r.policy == "simple" || r.set_id != null])
    error_message = "Every non-simple record needs a set_id."
  }
}

variable "private_records" {
  description = "A records in the private zone (internal nodes, database endpoints)."
  type = map(object({
    name    = string
    records = list(string)
    ttl     = optional(number, 30)
  }))
  default = {}
}

variable "tags" {
  type    = map(string)
  default = {}
}

resource "aws_route53_zone" "private" {
  name = var.private_zone_name
  vpc {
    vpc_id = var.vpc_id
  }
  tags = var.tags

  # Additional VPC associations are managed outside this module.
  lifecycle { ignore_changes = [vpc] }
}

resource "aws_route53_zone" "public" {
  count = var.public_zone_name == null ? 0 : 1
  name  = var.public_zone_name
  tags  = var.tags
}

resource "aws_route53_health_check" "this" {
  for_each          = var.health_checks
  fqdn              = each.value.fqdn
  port              = each.value.port
  type              = each.value.type
  resource_path     = startswith(each.value.type, "HTTP") ? each.value.path : null
  request_interval  = each.value.interval
  failure_threshold = each.value.failure_count
  tags              = merge(var.tags, { Name = each.key })
}

resource "aws_route53_record" "alias" {
  for_each = var.public_zone_name == null ? {} : var.alias_records

  zone_id        = aws_route53_zone.public[0].zone_id
  name           = each.value.name
  type           = "A"
  set_identifier = each.value.policy == "simple" ? null : each.value.set_id
  health_check_id = (
    each.value.health_check == null ? null : aws_route53_health_check.this[each.value.health_check].id
  )

  alias {
    name                   = each.value.target_dns
    zone_id                = each.value.target_zone_id
    evaluate_target_health = each.value.evaluate_target_health
  }

  dynamic "weighted_routing_policy" {
    for_each = each.value.policy == "weighted" ? [1] : []
    content {
      weight = each.value.weight
    }
  }

  dynamic "failover_routing_policy" {
    for_each = each.value.policy == "failover" ? [1] : []
    content {
      type = each.value.failover
    }
  }

  dynamic "latency_routing_policy" {
    for_each = each.value.policy == "latency" ? [1] : []
    content {
      region = each.value.region
    }
  }
}

resource "aws_route53_record" "private" {
  for_each = var.private_records
  zone_id  = aws_route53_zone.private.zone_id
  name     = "${each.value.name}.${var.private_zone_name}"
  type     = "A"
  ttl      = each.value.ttl
  records  = each.value.records
}

output "private_zone_id" {
  value = aws_route53_zone.private.zone_id
}

output "public_zone_id" {
  value = var.public_zone_name == null ? null : aws_route53_zone.public[0].zone_id
}

output "public_name_servers" {
  value = var.public_zone_name == null ? [] : aws_route53_zone.public[0].name_servers
}
