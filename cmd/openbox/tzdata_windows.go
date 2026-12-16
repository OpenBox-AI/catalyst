package main

// Windows supplies the local clock zone but Desktop also sends named IANA
// zones in FinOps queries. Ship those rules with the standalone CLI.
import _ "time/tzdata"
