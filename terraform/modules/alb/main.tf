terraform {
  required_version = ">= 1.5"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

variable "name" {
  type = string
}

variable "vpc_id" {
  type = string
}

variable "subnet_ids" {
  description = "Public subnets, one per AZ."
  type        = list(string)
}

variable "security_group_ids" {
  type = list(string)
}

variable "certificate_arn" {
  description = "ACM certificate. When set, HTTP redirects to HTTPS and rules attach to the HTTPS listener."
  type        = string
  default     = null
}

variable "target_groups" {
  description = "Named target groups (one per upstream pool)."
  type = map(object({
    port                  = number
    health_check_path     = optional(string, "/healthz")
    deregistration_delay  = optional(number, 30)
    algorithm             = optional(string, "least_outstanding_requests")
    health_check_interval = optional(number, 10)
    healthy_threshold     = optional(number, 2)
    unhealthy_threshold   = optional(number, 3)
  }))
}

variable "default_target_group" {
  type = string
}

variable "rules" {
  description = "Host/path routing rules evaluated by priority."
  type = list(object({
    name          = string
    priority      = number
    target_group  = string
    host_headers  = optional(list(string), [])
    path_patterns = optional(list(string), [])
  }))
  default = []

  validation {
    condition     = length(distinct([for r in var.rules : r.priority])) == length(var.rules)
    error_message = "Rule priorities must be unique."
  }
}

variable "idle_timeout" {
  type    = number
  default = 60
}

variable "tags" {
  type    = map(string)
  default = {}
}

resource "aws_lb" "this" {
  name                       = var.name
  load_balancer_type         = "application"
  subnets                    = var.subnet_ids
  security_groups            = var.security_group_ids
  idle_timeout               = var.idle_timeout
  drop_invalid_header_fields = true
  enable_deletion_protection = false
  tags                       = var.tags
}

resource "aws_lb_target_group" "this" {
  for_each                          = var.target_groups
  name                              = "${var.name}-${each.key}"
  port                              = each.value.port
  protocol                          = "HTTP"
  vpc_id                            = var.vpc_id
  deregistration_delay              = each.value.deregistration_delay
  load_balancing_algorithm_type     = each.value.algorithm
  load_balancing_cross_zone_enabled = true

  health_check {
    path                = each.value.health_check_path
    interval            = each.value.health_check_interval
    healthy_threshold   = each.value.healthy_threshold
    unhealthy_threshold = each.value.unhealthy_threshold
    matcher             = "200-399"
  }

  tags = merge(var.tags, { Pool = each.key })

  lifecycle { create_before_destroy = true }
}

resource "aws_lb_listener" "http" {
  load_balancer_arn = aws_lb.this.arn
  port              = 80
  protocol          = "HTTP"

  dynamic "default_action" {
    for_each = var.certificate_arn == null ? [1] : []
    content {
      type             = "forward"
      target_group_arn = aws_lb_target_group.this[var.default_target_group].arn
    }
  }

  dynamic "default_action" {
    for_each = var.certificate_arn != null ? [1] : []
    content {
      type = "redirect"
      redirect {
        port        = "443"
        protocol    = "HTTPS"
        status_code = "HTTP_301"
      }
    }
  }
}

resource "aws_lb_listener" "https" {
  count             = var.certificate_arn == null ? 0 : 1
  load_balancer_arn = aws_lb.this.arn
  port              = 443
  protocol          = "HTTPS"
  ssl_policy        = "ELBSecurityPolicy-TLS13-1-2-2021-06"
  certificate_arn   = var.certificate_arn

  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.this[var.default_target_group].arn
  }
}

locals {
  rules_listener_arn = var.certificate_arn == null ? aws_lb_listener.http.arn : aws_lb_listener.https[0].arn
}

resource "aws_lb_listener_rule" "this" {
  for_each     = { for r in var.rules : r.name => r }
  listener_arn = local.rules_listener_arn
  priority     = each.value.priority

  action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.this[each.value.target_group].arn
  }

  dynamic "condition" {
    for_each = length(each.value.host_headers) > 0 ? [1] : []
    content {
      host_header {
        values = each.value.host_headers
      }
    }
  }

  dynamic "condition" {
    for_each = length(each.value.path_patterns) > 0 ? [1] : []
    content {
      path_pattern {
        values = each.value.path_patterns
      }
    }
  }
}

output "dns_name" {
  value = aws_lb.this.dns_name
}

output "zone_id" {
  value = aws_lb.this.zone_id
}

output "arn_suffix" {
  value = aws_lb.this.arn_suffix
}

output "target_group_arns" {
  value = { for k, tg in aws_lb_target_group.this : k => tg.arn }
}

output "target_group_arn_suffixes" {
  value = { for k, tg in aws_lb_target_group.this : k => tg.arn_suffix }
}
