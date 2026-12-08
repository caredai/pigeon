// Atlas project file. The dev database is a throwaway PostgreSQL 18
// container Atlas starts to compute diffs.
env "local" {
  src = "file://schema/schema.sql"
  dev = "docker://postgres/18/dev?search_path=public"
  migration {
    dir = "file://migrations"
  }
  format {
    migrate {
      diff = "{{ sql . \"  \" }}"
    }
  }
}
