function __agenta_complete
    set -l words (commandline -opc)
    command agenta __complete $words[2..-1]
end

complete -c agenta -f -a '(__agenta_complete)'
