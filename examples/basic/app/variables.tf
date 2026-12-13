variable "project" {
  type    = string
  default = "demo"
}

variable "environment" {
  type    = string
  default = "dev"
}

variable "notes" {
  type = map(object({
    text = string
    mode = optional(string)
  }))
  default = {
    hello = { text = "Hello from \"hecl\"" }
  }
}
