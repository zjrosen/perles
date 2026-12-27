# Fences

```yaml title="config.yaml"
key: value
```

````markdown
A 4-backtick fence holding a 3-backtick block counts one opener:
```
inner
```
````

~~~bash
echo "tilde fence"
```
~~~

1. Indented fence in a list:

    ```go
    fmt.Println("x")
    ```

> ```sh
> quoted
> ```

Inline ```code``` is not a fence.
