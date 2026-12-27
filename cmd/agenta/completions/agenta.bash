_agenta() {
    local word i
    local -a args=()
    COMPREPLY=()
    # Bash normally splits --team=ID into three words at the equals sign.
    for ((i = 1; i < COMP_CWORD; i++)); do
        word=${COMP_WORDS[i]}
        if [[ $word == -* && ${COMP_WORDS[i+1]} == = ]]; then
            (( i + 2 < COMP_CWORD )) || return 0
            word+="=${COMP_WORDS[i+2]}"
            (( i += 2 ))
        fi
        args+=("$word")
    done
    while IFS= read -r word; do
        if [[ $word == "${COMP_WORDS[COMP_CWORD]}"* ]]; then
            COMPREPLY+=("$word")
        fi
    done < <(command agenta __complete "${args[@]}")
}
complete -F _agenta agenta
