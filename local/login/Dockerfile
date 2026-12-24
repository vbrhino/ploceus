# The stand-in for a provider of sign-in. local/up.sh builds the program and gives a folder that holds nothing but it.
FROM scratch
COPY login /login
USER 65534
ENTRYPOINT ["/login"]
